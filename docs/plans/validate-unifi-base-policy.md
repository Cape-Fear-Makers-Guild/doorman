# Plan: validate `UNIFI_BASE_ACCESS_POLICY_ID` and repair members missing it

Audience: an implementing agent. Read `CLAUDE.md` first (no new member-mutating CLI
subcommands; screenshots for any UI change; templ files need `go tool templ generate ./...`
and the generated `_templ.go` committed).

## Problem

A sync ran with an invalid `UNIFI_BASE_ACCESS_POLICY_ID`. Newly created door users were
created in UniFi but `AssignPolicy` failed, so they have no base access policy and no
door access. Three behaviours combined:

1. `Engine.completeUnifi` (`internal/reconcile/engine.go`) records an `AssignPolicy`
   failure with `recordErr`, then deliberately falls through and persists
   `row.UnifiUserID` so the door user isn't re-created next pass.
2. `completeUnifi` is only planned for rows where `UnifiUserID == ""`
   (`ActionCompleteUnifi` case in the pass's unified walk), so a row that already has an
   id is never retried.
3. The snapshot already detects the symptom: `audit.Classify` yields `MissingPolicy`
   (`missing_policy` problem code) and `MemberStatus.UnifiHasPolicy` is false. Nothing
   acts on it. Only `fix_unifi_drift` (deactivated status) is auto-repaired.

Nothing validates the policy id at startup. Note `config.integrationVars` already
rejects an *empty* value in check/sync mode, so the gap is a non-empty id that the
controller doesn't know.

## Goals (in implementation order)

1. Validate the policy id against the controller before any mutation that depends on it.
2. Surface the result on the Diagnostics page.
3. Make an `AssignPolicy` failure explicit, safe and retried.
4. Add an automatic repair action for existing members who lack the policy.

Each part should be its own commit; parts 1-2 can ship without 3-4.

## Facts to verify first (use `cmd/unifi-check`, read-only mode, against a real controller)

Do not guess these; encode what you observe in test fixtures and code comments.

- **What does `GET /api/v1/developer/access_policies/{id}` return for a nonexistent id?**
  Expect an `*unifi.APIError` (HTTP 4xx, or 200 with a non-`SUCCESS` envelope `code`).
  Part 1 classifies on this.
- **Does `PUT /users/{id}/access_policies` replace or append?** `Client.AssignPolicy`
  sends `{"access_policy_ids":[policyID]}`. If it replaces, Part 4 must not use it as-is
  or it will strip any other policies a user has (see Part 4).

## Part 1: validate the policy before mutating

### Code

- `internal/reconcile/engine.go`, `DoorAccess` interface: add
  `GetAccessPolicy(ctx context.Context, policyID string) (unifi.AccessPolicy, error)`.
  `unifi.HTTPClient.GetAccessPolicy` already exists (used by `cmd/unifi-migrate`), so
  no client change. Update `fakeDoor` in `internal/reconcile/engine_test.go` with the
  method plus `policyErr error` and `policyName string` fields; update any other
  `DoorAccess` fakes (`grep -rn "AssignPolicy(" --include=*_test.go`).
- New `internal/reconcile/policy.go`:

  ```go
  // ErrPolicyInvalid means the controller definitively rejected the base policy id.
  var ErrPolicyInvalid = errors.New("unifi base access policy is invalid")

  // ValidateBasePolicy returns the policy's display name, or an error wrapping
  // ErrPolicyInvalid when the controller answers that the policy doesn't exist
  // (a non-retryable *unifi.APIError per retryable()/httpStatus()). Transport errors
  // and 429/5xx are returned as-is, NOT wrapped: "can't tell" is not "invalid".
  func (e *Engine) ValidateBasePolicy(ctx context.Context) (string, error)
  ```

  Call through `retry(ctx, e.log, "unifi.GetAccessPolicy", ...)`. An empty
  `BaseAccessPolicyID` is `ErrPolicyInvalid` (defence in depth; config already rejects it).
- Engine state: add to `Engine` a mutex-guarded `policyState{checkedAt time.Time, err error}`
  and a helper:

  ```go
  // requirePolicy returns ErrPolicyInvalid-wrapped error if the base policy is known
  // bad. Uses the cached result if it is < policyRecheck (1 minute) old, else
  // re-validates. A transient validation error (controller unreachable) returns nil
  // without caching: the real UniFi call will fail on its own, and we must not block
  // work on a flaky probe.
  func (e *Engine) requirePolicy(ctx context.Context) error
  ```

  Use `e.opt.Now` for the clock so tests can control the cache.
- **Per pass**: at the top of `ReconcileOnce`, force a re-validation (ignore cache).
  Log the policy name at Debug on success; on `ErrPolicyInvalid` call
  `e.recordErr(&sum, "unifi base access policy invalid; UniFi-dependent actions withheld", err, "policy_id", ...)`.
- **Gate every path that creates a door user**, so a bad id can't produce another
  policy-less member. Call `requirePolicy` *before* the first side effect:
  - `provisionNew` (`engine.go`): before `createGoogleUser`, so no orphan Google
    account is created. On failure: `recordErr`-style return `false`.
  - `completeUnifi` (`engine.go`): at entry, return without calling `createUnifiUser`.
  - `ProvisionManual` (`manual.go`, before the `google.CreateUser` retry) and
    `ProvisionDependent` (`dependent.go`, same place): return the error to the caller
    (it is shown in the dashboard and logged by `Runner.Do`).
  - In the pass walk, planned `provision` and `complete_unifi` actions get
    `" (WITHHELD: unifi base access policy invalid)"` appended to `Reason`, mirroring
    how the suspend guard labels withheld suspensions, and are not applied.
  - Reactivate/suspend/drift/name/welcome actions do **not** depend on the policy and
    must still run.
- **Startup** (`internal/cli/serve.go`, in the `a.cfg.Mode != config.ModeViewer` branch,
  after deps are built and before `reconcileLoop`/`ListenAndServe`):
  - `ModeSync`: `ErrPolicyInvalid` is fatal: return an error naming the env var and the
    policy id so the container exits with a clear message. A transient error logs WARN
    and continues (the per-pass check will catch it).
  - `ModeCheck`: log at ERROR and continue (check mode mutates nothing; the dashboard
    still needs to come up to show the error).
  - Add `Runner.ValidateBasePolicy` passthrough only if serve.go needs it; otherwise
    call `d.engine`.

### Tests (`internal/reconcile`, table style as in `engine_test.go`)

- `ValidateBasePolicy`: ok returns name; API 404 -> `errors.Is(err, ErrPolicyInvalid)`;
  transport error and 503 -> not `ErrPolicyInvalid`; empty id -> invalid.
- Pass with invalid policy and `apply=true`: no `door.created`, no Google user created,
  provision plan row carries `WITHHELD`, `sum.Errors >= 1`, suspensions/reactivations
  still happen.
- Pass with a transient probe error: provisioning proceeds.
- `requirePolicy` cache: second call within a minute doesn't hit the fake; after the
  clock advances it does.
- `ProvisionManual` and `ProvisionDependent` return the error and create nothing when
  the policy is invalid.

## Part 2: Diagnostics

- `internal/reconcile/diagnose.go`: add a fourth check, "UniFi base access policy",
  after "UniFi Access". `diagnoseCheck` currently hard-codes the detail `"reachable"`;
  generalise it so a check can return its own OK detail (here: the policy's display
  name, e.g. `Base access policy "Members" (<id>)`). Failure detail is the error text.
- No web change needed: `internal/web/handlers.go` renders whatever `Diagnose` returns.
  Confirm the Diagnostics template doesn't assume exactly three rows.
- Tests: extend the existing Diagnose tests (search `Diagnose` in `*_test.go`) for
  ok / invalid / transient. Per `CLAUDE.md`, capture a screenshot of the Diagnostics
  page via `cmd/screenshot` (extend `cmd/seed-testdb` only if a richer fixture is needed).

## Part 3: make an `AssignPolicy` failure explicit, safe, retried

Decision: **keep** persisting `UnifiUserID` after a failed `AssignPolicy` (it prevents
duplicate door users; creation already adopts on 409 but persisting is cheaper and
safer). The retry comes from Part 4, not from re-running `completeUnifi`.

- `completeUnifi`: enrich the failure with context:
  `e.recordErr(sum, "assign unifi policy failed; member has no door access until repaired", err, "email", ..., "member_id", row.ID, "unifi_user_id", unifiID, "policy_id", e.opt.BaseAccessPolicyID)`.
  (recordErr's kv pairs end up in the dashboard run error text; no PII beyond the email
  already logged there.)
- Remove the now-misleading Debug line `unifi policy assigned` when the assignment
  failed (currently logged unconditionally after the `if`); log it only on success.
- Test: seed `fakeDoor` with an `assignErr`; run a pass with apply; assert the row is
  persisted with the unifi id, an error is recorded, and (after fixing `assignErr`)
  the *next* pass plans and applies `fix_unifi_policy` for it (Part 4).

## Part 4: repair members who lack the base policy

### Domain / plan plumbing

- `internal/domain/types.go`: add `ActionFixUnifiPolicy = "fix_unifi_policy"` next to
  `ActionFixUnifiDrift`. The `planned_actions.type` column is free TEXT (the migration
  comment is informational only), so no migration is needed. Optionally update the
  comment in `internal/store/migrations/003_planned_actions.sql`? Don't edit applied
  migrations; leave it.
- `internal/web/view.go`, `planActionOrder`: add
  `{domain.ActionFixUnifiPolicy, "Assign missing UniFi access policy"}` after the drift
  entry. Check `plan.templ` for any per-type switch.
- `countPlan` (`engine.go`): leave policy fixes out of the summary counters
  (`ReconcileRun` has no field for them and adding one needs a migration; not worth it).
  They still show in the persisted plan.

### Detection (`internal/reconcile/snapshot.go`)

- `snapshot` returns `(byWixID, driftFixes, nameFixes)` today; add a fourth return
  `policyFixes []*domain.Member`. In the per-member loop, inside the
  `if uu, ok := byUnifiID[row.UnifiUserID]` branch, after `st.UnifiHasPolicy` is set:
  append `row` when **all** of: `row.Status == domain.StatusMemberActive`,
  `uu.Status == unifi.StatusActive`, `!uu.HasPolicy(e.opt.BaseAccessPolicyID)`, and the
  member is meant to have door access (`st.WixEntitled || row.ManagedBy == domain.ManagedByManual`).
  An unentitled active row is about to be suspended; don't fix what is being revoked.
- Update the caller in `ReconcileOnce` and any test calling `snapshot` directly.

### Application (`ReconcileOnce`, new step after the drift-fix step)

- For each `policyFixes` row: `planAction(domain.ActionFixUnifiPolicy, row, "active but UniFi door user lacks the base access policy")`.
- If `requirePolicy` reports invalid, label `(WITHHELD: unifi base access policy invalid)`
  and don't apply (otherwise the repair just fails every pass).
- If applying: add the policy **without removing existing ones**. The existing
  `Client.AssignPolicy` PUTs `[]string{policyID}`; if the Facts section showed it
  replaces, add a client method, e.g.
  `unifi.HTTPClient.SetPolicies(ctx, userID, policyIDs []string)` (same endpoint,
  caller passes the union), expose it on `DoorAccess` as `EnsurePolicy(ctx, user unifi.User, policyID string)`
  that computes `union(user.AccessPolicyIDs, policyID)`, and have the repair use that.
  The snapshot has the live `unifi.User` (`byUnifiID`), so pass `AccessPolicyIDs`
  through the fix list (e.g. a small `policyFix{row, user}` struct, like `nameFix`).
  If the Facts show it appends, plain `AssignPolicy` is fine and none of this is needed.
- Wrap the call in `retryErr(ctx, e.log, "unifi.AssignPolicy", ...)`; on error
  `recordErr(&sum, "assign missing unifi policy failed", err, "member_id", row.ID, ...)`;
  on success log Debug `member policy repaired`.
- Idempotent by construction: next pass the snapshot sees the policy and drops the row.

### Tests

- Active entitled member whose fake UniFi user lacks the policy: check-mode pass plans
  `fix_unifi_policy` and mutates nothing; sync-mode pass calls the door and records it.
- Not planned for: suspended row, unentitled active row, deactivated UniFi user, user
  that already has the policy, user not in the controller (`stale_unifi_id` handles it).
- Existing other policies on the user survive the repair (assert the PUT body/union).
- Policy invalid: repair is planned but WITHHELD and not applied.

## Rollout / immediate remediation

1. Fix `UNIFI_BASE_ACCESS_POLICY_ID` (the opaque policy id, not the display name; see
   README "UNIFI_BASE_ACCESS_POLICY_ID").
2. Before the new code ships, find affected members: dashboard Problems page,
   "Missing access policy"; or `go run ./cmd/unifi-audit` with `-policy-id` against
   the live API.
3. After it ships, run in `check` mode first: the plan should list one
   `fix_unifi_policy` per affected member, then switch to `sync`.

## Out of scope

- Welcome-email gating on door-policy success.
- Validating Google/Wix settings the same way.
- A CLI command to repair (see `CLAUDE.md`: mutations belong in the dashboard/reconcile).

## Definition of done

`go build ./... && go vet ./... && go test ./...` pass; new tests above exist;
README env table notes that `UNIFI_BASE_ACCESS_POLICY_ID` is validated at startup (sync
mode refuses to start on an invalid id); screenshot of the Diagnostics page (and the Plan
page showing a `fix_unifi_policy` row) shared in the PR.
