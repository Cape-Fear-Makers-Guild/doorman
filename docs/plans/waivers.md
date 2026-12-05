# Plan: signed waivers from WaiverForever

Audience: an implementing agent. Read `CLAUDE.md` first (no new member-mutating CLI
subcommands; sandbox scenarios and screenshots for any feature or UI change; templ files
need `go tool templ generate ./...` and the generated `_templ.go` committed).

Tracks [issue #4](https://github.com/Cape-Fear-Makers-Guild/doorman/issues/4), including
the requirements carried over from #14 and the 2026-11-24 and 2026-11-25 clarifications.
Decisions are current as of 2026-11-25.

## Summary

Each sync pass, doorman pulls every approved waiver for our template from WaiverForever,
keeps a copy in SQLite, and matches each waiver to a person. A signed waiver becomes a
**requirement for door access**. Every entitled adult needs their own waiver, whether
they're entitled through Wix, a family plan, or a UniFi group. Minors on a family plan
are covered by a parent's waiver. Anyone without a waiver is deactivated in UniFi until a
waiver matches, and reactivated automatically once it does. A waiver signed by someone
under 18 doesn't count. The waiver's PIN, left-padded with zeros to six digits, becomes
the door PIN for anyone whose UniFi user has no PIN yet.

## Background

### Requirements

| Requirement | Source |
| --- | --- |
| Match a member's waiver by `LoginEmail` first, then each `Contacts` email in order. This logic lives in the engine, not the client. | #14, carried into #4 |
| Every entitled person needs a waiver. "Entitled" means whatever `reconcile.Resolve` returns, which includes members of a UniFi group who aren't entitled through Wix. | #14 + 2026-11-24 clarification |
| No signed waiver means the person is deactivated in UniFi. | 2026-11-24 clarification |
| Set the door PIN from the waiver only when the UniFi user has no PIN (`HasPIN()` is false). Never overwrite a PIN. | 2026-11-19 comment |
| The waiver form doesn't enforce six digits. Left-pad a shorter PIN with zeros. | 2026-11-24 clarification |
| A waiver signed by someone under 18 (from the DOB field) doesn't count, and it's called out on the Problems page. | 2026-11-24 comment |
| Each adult on a family plan signs their own waiver. Minors are listed on a parent's waiver. | 2026-11-24 comment + clarification |
| Nice to have: suggest family links from fuzzy address matching, and suggest name matches on the Links page when no email matches. | 2026-11-24 comment |

The template fields we care about are titled `Name`, `DOB`, `Email`, `Address`, and
`Select a six-digit numeric PIN number for door access`.

### What the WaiverForever API offers

The [API docs](https://docs.waiverforever.com/#get-signed-waiver) describe a small REST
API at `https://api.waiverforever.com`. It authenticates with an `X-Api-Key` header and
allows 300 requests per minute per key.

| Need | Endpoint | Notes |
| --- | --- | --- |
| Pull all waivers for our template | `POST /openapi/v1/waiver/search` | Body: `template_ids`, `status`, `page`, `per_page` (default 10, no documented max), `start_timestamp`/`end_timestamp`. Returns `total`. There's no search by email. |
| One waiver in full | `GET /openapi/v1/waiver/{waiver_id}` | Same shape as search results, plus `device` and `pictures`, which we don't need. |
| Check that the field titles exist | `GET /openapi/v1/template/{id}/getSampleWaiver` | Returns a sample waiver with the template's fields. |
| Check the key at startup | `GET /openapi/v1/auth/userInfo` | Returns the account `username`. |
| Push on sign | Webhooks (`pdf_generated`, `new_waiver_accepted`) | The signature scheme is underspecified, and the sample code in the docs is broken. |

The parts of the waiver shape that matter:

- **Status.** `status` is `pending`, `approved`, or `revoked`. `signed_at` is a Unix
  time, and it's 0 unless the waiver is approved.
- **Filled fields.** `data` is a list of `{id, title, type, value}` plus type-specific
  keys. A `name_field` has `first_name`/`last_name`. A `date_field` has
  `year`/`month`/`day`. An `address_field` has `first_line`, `city`, `state`, `zipcode`.
  An `email_field` has `value`.
- **Field identity.** The docs only promise `title`. A field's `id` is a per-waiver
  integer, and the stable `uid` appears only on sample and prefill fields, not on signed
  waivers.
- **No PIN or DOB types.** The PIN is probably a `short_answer_field`, which is free text
  and the reason we have to normalize it. DOB is a `date_field` or a short answer. We
  need to check the real template.
- **Minors.** Minors on a parent's waiver arrive in a `container_field.result_list`, one
  list of fields per minor (in the docs' example, a name and an email). This is how we
  match family minors.

## Design

### Fetch everything each pass rather than looking up one email at a time

The API has no search by email, so each sync pass pages through
`POST /openapi/v1/waiver/search` with our `template_ids` and `status: approved`. With
`per_page` at 100, a few thousand waivers take a few dozen calls, far under 300 a minute.
A full pull also catches waivers that were revoked, which a `start_timestamp`
incremental pull would miss.

### Changes by package

| Where | Change |
| --- | --- |
| `internal/waiverforever` (new) | A dependency-light client in the same style as `internal/wix`. `ListApproved(ctx, templateID)` pages search results into `[]Waiver{ID, SignedAt, First, Last, Email, DOB, Address, PIN, Minors}`. Fields are pulled by **title** (the only identity the docs promise), and the titles are configurable. `Ping` calls `auth/userInfo`, then checks that `getSampleWaiver` contains all five titles, so a renamed field shows up on the diagnostics page instead of silently matching nothing. |
| `internal/unifi` | A `SetPIN(ctx, userID, pin)` call: `PUT /api/v1/developer/users/{id}/pin_codes` with `{"pin_code":"…"}` (confirmed on our console 2026-12-05; see "UniFi PIN behavior" below). This reverses the client's "PIN management is intentionally manual" note, on purpose and narrowly. There's still no update or rotation path. |
| `internal/store` | Migration `018_waivers.sql` adds four tables (see below). |
| `internal/reconcile` | A match step after Wix and UniFi are loaded, the waiver requirement in the door entitlement, and a `set_pin` planned action. |
| `internal/audit` + `internal/web` | New Problems groups, a Waiver card on the member page, and an "Unmatched waivers" section on the Links page. |
| `internal/config`, `.env.example`, README | `WAIVERFOREVER_API_KEY`, `WAIVERFOREVER_TEMPLATE_ID`, optional `WAIVERFOREVER_FIELD_{NAME,DOB,EMAIL,ADDRESS,PIN}` title overrides, and two switches: `WAIVER_PIN_SYNC` (on/off) and `WAIVER_ENFORCE` (on/off). |

The migration's tables:

- `waivers` is the last good snapshot: waiver id, signed_at, name, normalized email, the
  minors' names (each with whether they've turned 18 since), an `age` (`adult`, `minor`,
  or `unknown` for an unreadable DOB, so the two cases can be told apart), and a `pin_ok`
  flag.
- `waiver_pull` is one row recording when the last good pull happened, so "no waivers"
  and "never pulled" can be told apart.
- `waiver_links` holds manual links from a waiver to a member.
- `waiver_exemptions` holds people excused from the waiver requirement.
- `waiver_suggestions` holds the last pass's unmatched waiver entries (a signer who
  matched no one, or a minor on a valid waiver who covers no one), each with the name
  matches (and later address matches) suggested for it, for the Links page. Migration 019
  reshaped it for that: an entry is a row with an empty `member_id`.

The PIN, DOB, and address are **never stored**. They're used in memory during the pass
and then dropped.

### Matching a waiver to a person

1. **Who needs a waiver.** Everyone `reconcile.Resolve` marks entitled: Wix subscribers,
   family members, and UniFi group members who aren't in Wix at all. Adults need their
   own waiver. A family minor is covered by a parent's waiver.
2. **Exemptions.** A person in `waiver_exemptions` is treated as covered: no problem is
   raised and they're never deactivated for a missing waiver. They get no PIN from a
   waiver.
3. **Index.** Normalize each approved waiver's `Email` (trim, lowercase) and index the
   waiver under it. Also index each minor in the waiver's `container_field` by
   normalized name, attached to that waiver. Revoked and pending waivers never count.
   Waivers don't expire.
4. **Manual links win.** If `waiver_links` ties a person to a waiver, either as the
   signer or as a minor listed on it, that's the match, whatever the emails say.
5. **Email fallback.** For Wix members, try `LoginEmail`, then each `Contacts` email in
   order, and stop at the first email that has any waivers. This is the same loop
   `PersonalEmail()` and `audit/crossref.go` already use, factored into one helper. For
   UniFi group members with no Wix record, use the UniFi user's email.
6. **Age.** A signer's waiver is valid when they were 18 or older on `signed_at`,
   computed from DOB. DOB is read from `date_field` `year/month/day` or from a short
   answer in common layouts. A DOB we can't parse counts as not valid and is flagged,
   never assumed to be adult.
7. **Adults.** An adult is covered if any of their own matched waivers is valid. The
   newest valid one supplies the PIN.
8. **Family minors.** A family dependent with no waiver of their own is covered when a
   valid waiver from their sponsor, or from another adult in the same family, lists them
   as a minor. The names have to match exactly after normalization. A near match (edit
   distance of 2 or less) goes to the Links page to be confirmed instead of counting
   automatically. If the minors section has a DOB and the minor is now 18 or older, they
   stay covered but get flagged as `minor_now_adult` to handle separately.
9. **One adult waiver, one adult.** Each adult signs their own, so a signer's waiver
   counts for only one adult. If a shared email (often a sponsor's) matches several
   adults, the one whose name matches the waiver's `Name` gets it. If none match, nobody
   gets it and the waiver goes to the Links page.

### PIN step

The waiver form doesn't enforce the PIN format, so doorman normalizes the PIN first:

1. Strip spaces and dashes.
2. It must then be 1 to 6 digits.
3. Left-pad it with zeros to six: `4821` becomes `004821`.

Anything with letters, or longer than six digits, can't be used.

When a covered adult has a usable PIN and their UniFi user has `HasPIN()` false, the plan
gets a `set_pin` action. That covers new users right after creation, and backfills
existing users who never had a PIN. A user who already has a PIN is never touched.
Minors get no PIN from doorman: we set those by hand in UniFi. The action goes through
the normal plan, dry-run, and audit_log path, recording that a PIN was set from waiver X
but never the PIN itself. If UniFi rejects the PIN (for example because another user
already has it), the action fails, and the person is flagged instead of being retried on
every pass.

`WAIVER_PIN_SYNC` defaults to off, so the first deploys only *plan* PIN sets. We read the
Plan page to see how many existing no-PIN users would be backfilled, and then switch it
on. That count also goes through the existing mass-change guard.

As built (2026-12-05): the "mass-change guard" is a third guard beside the creation
and suspension ones. It uses the creation guard's limit (`MAX_PROVISION_PER_PASS`, or
10% of active members) and its own override, **Set N withheld door PINs anyway**
(`PassOptions.AllowPINs`, `reconcile_runs.withheld_pins`). A refusal is kept in
`waiver_pin_rejections` (migration 021), by member and waiver, so a newer waiver's PIN
is still tried. Only a response with UniFi's `CODE_SYSTEM_ERROR` code counts as a
refusal (whatever its HTTP status, which the probe didn't show); any other failure, such
as a network error, fails the action and it's tried again next pass.

### Enforcement: no waiver, no door

Door access becomes "entitled **and** covered by a valid waiver." Google accounts and
roles are unaffected: only the UniFi user changes.

- **No grace period.** Nobody gets in without a waiver on file, which is what we need
  legally. A new member couldn't open the door before a waiver anyway, since the waiver
  is where their PIN comes from.
- **Existing users.** An active UniFi user with no valid waiver (none, revoked, or
  signed under 18), and no exemption, gets a planned `suspend` with the reason "no
  signed waiver." The existing reactivate path turns them back on in the first pass
  after a waiver matches, whether it's newly signed, linked by hand, or replaced by an
  exemption.
- **New members.** They're provisioned as today, but the UniFi user is created
  deactivated until a waiver matches. That way linking a waiver signed under another
  email is enough to turn the door on, with no second setup step.
- **Switch.** `WAIVER_ENFORCE` defaults to off. While it's off, these suspensions appear
  on the Plan page as withheld, so we can see exactly who would lose access before
  switching it on.
- **Guards.** Waiver-based suspensions count toward the existing mass-suspend guard.
  They're also skipped entirely in any pass where the waiver data is stale or withheld
  (see below), because a WaiverForever outage must never lock people out.

### Problems page

| Code | Who appears | Door effect |
| --- | --- | --- |
| `missing_waiver` | Entitled people (subscription, family, or UniFi group) not covered by any waiver, their own or a parent's, and not exempt | Deactivated while `WAIVER_ENFORCE` is on |
| `underage_waiver` | Adults whose only matched waivers were signed under 18, or have an unreadable DOB. Shows the waiver id, never the DOB. | Same as `missing_waiver` |
| `minor_now_adult` | People covered only as a minor on a parent's waiver who have since turned 18 (needs a DOB in the minors section) | None. A to-do for us. |
| `waiver_pin_unusable` | Adults with no UniFi PIN whose waiver PIN has letters, is longer than six digits, or was rejected by UniFi | None. They're covered, they just need a PIN set another way. |

These can't be dismissed: the existing dismiss mechanism covers only unmatched entries, not
member problems, and the real fixes (a manual waiver link or an exemption, in step 3)
clear the problem properly. Only active members are flagged: a suspended member with no
waiver isn't a to-do until they come back. Manual members need a waiver like everyone
else, since they have door access.

### When WaiverForever is down or looks wrong

Because a missing waiver turns off a door, this guard matters. If the fetch fails, the
pass goes on with the **last good snapshot**. The error is recorded on the run, nothing
new is flagged, and no PINs are set or waiver-based suspensions made. If a pull returns
far fewer waivers than the snapshot holds (under half, once the snapshot holds at least
five), the new data is withheld the
same way #117 withholds unrecognized Wix data. With no good snapshot at all (first boot,
bad key), enforcement doesn't run.

### Dashboard

- **Member detail.** A Waiver card shows the status (valid, covered as a minor, exempt,
  underage, none), the signed date, which email matched or that it was linked by hand,
  and a link to the waiver in the WaiverForever app. Write actions: **Link a waiver**,
  **Unlink**, **Exempt from waiver** (needs a reason), and **Remove exemption**.
  Exemptions are recorded in audit_log with who made them and why.
- **Links page.** A new "Unmatched waivers" list shows approved waivers, and the minors
  on them, that matched no one. Each one shows the suggestions stored in
  `waiver_suggestions`: people whose normalized name is a near match (edit distance of 2
  or less). Confirming a suggestion writes `waiver_links`, using the same confirm flow
  as today's links.
- **Family suggestions.** Each pass, while the addresses are in memory, doorman
  fuzzy-matches them across waivers. A waiver signer whose address matches a sponsor's,
  but who isn't in that family, is written to `waiver_suggestions` as a possible family
  member along with the score. The table is rebuilt on every pass, so it holds only
  waiver and member ids and never the address. A hash would have worked for exact
  matches only, which is why matching happens in memory instead. This waits until the
  rest has shipped.

## Rollout, sandbox, and testing

This ships as five PRs, each usable on its own. The order puts read-only visibility
first and the writes to UniFi last.

1. **Client and snapshot.** The `internal/waiverforever` client, the migration, the
   diagnostics check, and a read-only Waiver card on the member page. Once it's
   deployed, we compare the match rate against what we expect.
2. **Problems.** `missing_waiver`, `underage_waiver`, and `minor_now_adult`, including
   matching for family minors and UniFi group members, plus the stale-data guard.
   Discord's weekly problems report (#138) picks these up automatically.
3. **Links and exemptions.** The "Unmatched waivers" list, name suggestions for signers
   and minors, the Link and Unlink actions, and Exempt and Remove exemption. This ships
   before enforcement so every mismatch can be fixed by hand first.
4. **PINs** (shipped 2026-12-05). First, find out why the PIN question doesn't reach doorman (see "Debug: the
   PIN field is missing from the API" below); nothing else in this step works until it
   does. Then `unifi.SetPIN`, normalizing and zero-padding the PIN, the `set_pin` action
   (including the backfill), `waiver_pin_unusable`, and `WAIVER_PIN_SYNC` (default off).
5. **Enforcement.** The waiver requirement in the door entitlement, with no grace
   period, and `WAIVER_ENFORCE` (default off). We turn it on once the withheld
   suspensions on the Plan page are down to people who truly haven't signed.

Family address suggestions come after these.

**Sandbox.** A fake WaiverForever server goes in `internal/fakes`, alongside the Wix,
Google, UniFi, and Discord fakes, and a built-in scenario goes in
`internal/sandbox/scenarios/waivers.json`. The scenario has these people, with relative
dates:

- one waiver matched by login email
- one matched only by a secondary contact email
- an entitled member with no waiver (enforcement deactivates them)
- a brand-new member with no waiver (their UniFi user is created deactivated)
- a UniFi group member with no Wix record and no waiver
- an exempt UniFi group member with no waiver (left alone)
- an underage signer
- a waiver whose PIN is `4821` (padded to `004821`)
- a waiver whose PIN is `12a456` (unusable)
- an existing UniFi user with a PIN (must stay untouched)
- one with no PIN (gets a planned `set_pin` backfill)
- a family with two adults who each signed, plus a minor listed on one parent's waiver
- a minor on a parent's waiver who turned 18 last month (`minor_now_adult`, still active)
- a second family where the other adult hasn't signed
- an unmatched waiver for "Jon Smith" next to member "John Smith"
- an unmatched waiver whose address matches a sponsor's (a family suggestion)

Its `description` tells the tester to check the Problems page, link Jon on the Links
page, and flip `WAIVER_PIN_SYNC` and `WAIVER_ENFORCE`.

**Tests.**

- Client tests run against an `httptest` server that serves the API docs' example JSON
  from `testdata`. They cover paging up to `total`, field extraction by title, date and
  short-answer DOBs, minors read from `container_field`, and a 403 response.
- Table tests cover the matcher: email order, manual-link and exemption precedence,
  shared emails and the name tie-break, minors matched by name on a family adult's
  waiver, a minor turning 18, and the 18th birthday on the signing day.
- Table tests cover the PIN normalizer: `4821`, `0042`, `12 34 56`, `1234567`, `12a456`,
  and an empty PIN.
- Table tests cover fuzzy address matching, including that nothing address-shaped
  reaches the store.
- Engine tests with the fakes cover: `set_pin` only when `HasPIN()` is false, never for
  minors; deactivation only with `WAIVER_ENFORCE` on; reactivation once a waiver appears
  or an exemption is added; no suspensions on stale data; and the PIN missing from
  audit_log and logs.
- Screenshots cover the Problems, Links, Plan, and member pages, per CLAUDE.md.

## Decisions (2026-11-25)

| Question | Decision |
| --- | --- |
| Grace period before deactivation | None. Nobody gets in without a waiver on file, and a new member has no PIN until the waiver anyway. |
| A minor on a parent's waiver turns 18 | Flag as `minor_now_adult` on the Problems page. They keep access, and we follow up separately. |
| A family minor's PIN | Set by hand in UniFi. Doorman never sets PINs for minors. |
| Exempt people | None known today, but build `waiver_exemptions` with dashboard actions so we can use it later. |
| Storing addresses | Don't. Fuzzy-match in memory each pass and store only the resulting suggestions (ids and a score). |
| Backfilling PINs for existing no-PIN users | Yes, when they have a signed waiver with a usable PIN. |
| Waiver expiry | Waivers don't expire. |
| Manual members (2026-11-27) | Need a waiver too: they have door access, even though `Resolve` doesn't cover them. |
| Dismissing waiver problems (2026-11-27) | Not offered. Manual links and exemptions (step 3) are the way to clear one. |
| Suspended members (2026-11-27) | Not flagged. Only active members appear on the Problems page. |

## To verify before building

- [x] Field types (2026-11-27): DOB is readable on all 113 approved waivers (108 adult,
      5 minor, none unknown). `getSampleWaiver` for our template comes back in a shape that
      doesn't match a signed waiver (its minors `result_list` is an object, and no titled
      fields were read from it), so Diagnostics checks the newest signed waivers instead.
      The minors section is titled "please enter your minors' information (if
      appropriate)"; it's found by type (`container_field`), not by title.
- [x] Search pages at `per_page` 100 (113 waivers came back in two pages) on
      `api.waiverforever.com`.
- [ ] Whether signed waivers carry a stable `uid` (safer than titles).
- [x] **PIN field** (2026-12-05): WaiverForever fixed their API, and the PIN now
      comes through as a `number_field` whose `value` is a JSON number (`9725`), so
      any leading zeros the signer typed are lost. Doorman reads it as its digits and
      `NormalizePIN` pads it back to six.
- [x] The UniFi Access endpoint for assigning a PIN, and what it does with a PIN
      another user already has (2026-12-05, with throwaway users). See "UniFi PIN
      behavior" below.

## UniFi PIN behavior

Probed 2026-12-05 against our console with throwaway users (created, then deleted):

| What | Result |
| --- | --- |
| `PUT /api/v1/developer/users/{id}/pin_codes`, body `{"pin_code":"731942"}` | `SUCCESS`. |
| How a PIN shows on a user (single read and list) | `pin_code` is `null` with no PIN, `{"token":"<64 hex>"}` with one. `HasPIN()` already handles both. |
| The token | Not a plain hash of the PIN (not SHA-256/SHA-1/MD5/SHA-512, with or without a newline), so doorman can't check for a duplicate in advance. That's also good: the token isn't a reversible copy of the PIN. |
| A PIN another user already has | `CODE_SYSTEM_ERROR` "Server system error.", the same code as a real fault, and the user is left with no PIN. |
| A PIN held by a **deactivated** user | Also refused the same way: suspended users keep their PINs. |
| Setting a PIN on a user who already has one | `SUCCESS`, and the old PIN is **silently replaced**. `HasPIN()` is the only guard against overwriting. |
| Leading zeros (`038517`) | Accepted. |
| 4 digits, 7 digits, letters (`12a456`) | All accepted. UniFi doesn't validate the format; `NormalizePIN` must. |
| Setting a PIN on a deactivated user | Accepted. |

What this means for `set_pin`: normalize first and never send anything else; only
call it when `HasPIN()` is false; and treat a `CODE_SYSTEM_ERROR` from it as "PIN
rejected, probably already in use". Flag `waiver_pin_unusable` and don't retry that
waiver's PIN every pass, rather than reading it as an outage.

## Debug: the PIN field is missing from the API

Found 2026-11-27. The waiver form definitely asks for a door PIN, but none of the 20 most
recently signed approved waivers has a field with that title, or anything close, in
`waiver/search`'s `data`. Their 29 titles run from "Name" through the agreement
checkboxes to "Member's Full Name" and "Date". Every other field doorman reads is there.
Before building step 4, find out where the PIN goes. In rough order:

1. **Search vs. a single waiver.** Fetch one recent waiver that certainly answered the
   PIN question with `GET /openapi/v1/waiver/{id}`, and compare its field list (titles,
   types, keys, never values) with the same waiver from search. The docs say search
   omits some fields (`device`, `pictures`); it may drop more.
2. **Nesting.** Check whether the PIN sits inside another field: a `container_field`
   other than the minors section, a section or page field, or a key doorman doesn't
   read (`label`, `name`, `question`) with an empty `title`. Dump every field's type and
   keys, recursively, for one waiver.
3. **Template version or template.** Compare `template_version` across recent waivers,
   and list `GET /openapi/v1/templates`: the PIN question may be on a newer version
   than the signed waivers, or on a second template (a kiosk copy, say) that our
   `WAIVERFOREVER_TEMPLATE_ID` doesn't cover.
4. **Sensitive or hidden fields.** Check the question's settings in the WaiverForever
   template editor. A field marked private, sensitive, or excluded from exports or the
   API wouldn't come through, which would also explain why it isn't on the PDF or in
   search.
5. **Ask WaiverForever** if none of that finds it.

Whatever the probe prints must be titles, types, keys, and value shapes only (digits
as `9`, letters as `a`), never a PIN, name, or date. If the PIN turns out to be
unreachable through the API, step 4 needs a different source for PINs, and steps 3
and 5 go ahead without it.

## Risks

- **Locking out people who did sign.** This is the biggest risk now that a missing
  waiver deactivates a door and there's no grace period. Someone who signed under an
  unexpected email, or with a misspelled minor's name, loses access. The safeguards:
  Links ships before enforcement, enforcement defaults to off and previews on the Plan
  page, and stale data never causes suspensions.
- **Titles are the only field identity.** If someone renames a template field,
  extraction silently stops. The diagnostics check catches this on startup, and the
  stale-data guard stops it from becoming a wave of deactivations.
- **Shared emails in families.** A sponsor's email on several Wix contacts is the most
  likely source of wrong matches. The rule that an adult waiver counts for one adult,
  plus the name tie-break, sends these cases to manual review instead of guessing.
- **PINs from a form.** Zero-padding makes short PINs usable, but members may still
  choose weak PINs (`000001`) or one already in use. We pass the PIN through after
  normalizing it and leave policy to UniFi. If we want a denylist of trivial PINs, it
  goes in the `pin_ok` check.
- **Webhooks can wait.** An hourly pull means a new member can wait up to one pass for
  their PIN and door. The webhook signature scheme is too underspecified to build on
  now, so revisit it only if that delay turns out to matter.
