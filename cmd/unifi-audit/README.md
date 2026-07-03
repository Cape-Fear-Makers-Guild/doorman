# unifi-audit

One-shot, **read-only** health check for UniFi Access door users. It lists users
in a "bad" state and prints a human-readable report grouped by problem, with a
per-group summary count at the end. Exits non-zero on any API/IO error, and (with
`-fail-on-findings`) when any user is flagged — so it can run in CI or cron.

The classification and Wix cross-reference logic lives in `internal/audit`,
shared with the `doorman serve` web dashboard's reconcile snapshot step — this
binary is a thin CLI presentation layer over it, for ad hoc/CI use without
standing up the dashboard.

## Bad states flagged

- **No access method** — no PIN, NFC card, or Touch Pass. The user holds an access
  policy but cannot actually open any door.
- **Missing expected access policy** — active user lacks the configured base
  policy (only checked when a policy id is supplied).
- **Org-domain email** — a `cfmakers.com` (or other org) address. Door users
  should carry their personal email, since the reconciler matches on it; an
  org-domain address indicates a stale or hand-created entry.
- **No email address.**
- **No first or last name.**

A user can appear under multiple groups. The access-method, missing-policy,
no-email, and no-name checks apply to **active** users only; org-domain email is
flagged on deactivated users too (worth cleaning up).

## Wix cross-reference

When `WIX_API_KEY` and `WIX_SITE_ID` are set (both, or neither — setting only one
is a usage error), the audit also pulls all pricing-plan orders from Wix (reusing
`internal/wix` + `reconcile.IsEntitled`, exactly as `wix-check` does), resolves
each buyer, and matches members to door users by email (Wix personal email ↔ UniFi
`user_email`, case-insensitive), reporting:

- **Entitled Wix member with no UniFi entry** — entitled but can't be granted door
  access. A DEACTIVATED door user counts as an entry (the reconciler reactivates).
- **Unentitled Wix member with an ACTIVE UniFi user** — no longer entitled but can
  still open doors (the important one, security-wise).
- **ACTIVE UniFi user with no matching Wix member** — door access with no
  membership backing it.
- **Unmatchable** — entries excluded from the cross-reference rather than silently
  miscounted: ACTIVE door users with no email or an org-domain address, and
  entitled Wix members with no known email.

The cross-reference runs against whatever user source is selected, so it works
with `-from-file` too — but the Wix side always calls the live Wix API. Without
Wix credentials the bad-state audit runs unchanged and notes the skipped
cross-reference.

## Usage

```sh
# Live API (read-only). Defaults -policy-id to $UNIFI_BASE_ACCESS_POLICY_ID.
UNIFI_BASE_URL=https://<console-ip>:12445 \
UNIFI_BEARER_TOKEN=... \
UNIFI_TLS_INSECURE=true \
UNIFI_BASE_ACCESS_POLICY_ID=<policy-id> \
go run ./cmd/unifi-audit

# With the Wix cross-reference (same read-only key wix-check uses):
WIX_API_KEY=... WIX_SITE_ID=... go run ./cmd/unifi-audit

# As a CI/cron health check: exit 2 if anything is flagged.
... go run ./cmd/unifi-audit -fail-on-findings

# Offline, against the committed fixture (no credentials needed). The fixture uses
# testmakers.org as its stand-in org domain.
go run ./cmd/unifi-audit \
  -from-file internal/unifi/testdata/users.json \
  -org-domain testmakers.org \
  -policy-id aaaaaaaa-0000-0000-0000-000000000001
```

## Flags

| Flag | Default | Purpose |
|---|---|---|
| `-from-file` | _(unset)_ | Read users from a JSON file (a bare array, like `internal/unifi/testdata/users.json`) instead of the live API. Acts as a built-in mock; no credentials required. |
| `-org-domain` | `cfmakers.com` | Email domain treated as org-owned/stale. |
| `-policy-id` | `$UNIFI_BASE_ACCESS_POLICY_ID` | Expected base access policy id. Empty disables the missing-policy check. Must be the policy's opaque id, not its display name. |
| `-fail-on-findings` | `false` | Exit non-zero (2) if any user is flagged. |

Exit codes: `0` clean, `1` on any API/IO error, `2` with `-fail-on-findings` when
findings exist.

## API tokens

The UniFi token is read-only — it needs only:

| Permission | Level |
|---|---|
| People & Groups | **View** |
| Access Policy | **View** |
| everything else | None |

Access Policy View is needed because users are fetched with
`expand[]=access_policy` to resolve the policies attached to each user. See the
top-level README / `unifi-check` for how to generate the token and list policy ids.

The Wix key (for the optional cross-reference) is the same read-only API key
`wix-check` uses (Pricing Plans + Members read).
