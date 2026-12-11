<p align="center"><img src="docs/logo/doorman.svg" alt="Doorman logo: an open, lit doorway with a gear-shaped keyhole" width="160"></p>

# Doorman

Doorman keeps **CF Makers** membership in sync across systems. [Wix](https://www.wix.com)
is the billing source of truth; Doorman syncs who is *entitled* into
**Google Workspace** (account create/suspend) and **UniFi Access** (door user
create/deactivate + base policy), and emails each new member a one-time temp password.

It is a single, dependency-light Go binary that runs on-prem as a daemon. (The
optional [Discord bot](#discord-bot) adds the only substantial dependency,
`discordgo` and its WebSocket stack; nothing else in the binary needs them.)

## How it works

Every `POLL_INTERVAL` (default 10m) Doorman runs an idempotent sync pass.
A pass is **read-only by default**: it reads Wix, Google, and UniFi, refreshes the
dashboard's cached cross-system status, and records the **plan** — the list of
pending actions a full sync would take — but mutates nothing. It converges
the downstream systems only when told to **apply** (`--mode=sync` on `serve` —
see [Run modes](#run-modes); or the "Run full sync" button on the
dashboard).

"Sync pass" is the user-facing name. The code calls the same thing a
*reconcile* pass (the `reconcile` package, the `reconcile_runs` table,
`RECONCILE_MODE`); the two names mean the same thing.

Each pass:

1. Pull orders from Wix and compute the **entitled** set
   (a person is entitled if *any* of their orders is active, or canceled but still
   paid through the cycle, or paused). `ENDED` cuts access immediately — no grace
   period. A pause keeps access because pausing is how admins comp free months
   (Wix can't add them to a running subscription); cancel, don't pause, a member
   who is leaving. Wix exposes no resume date, so a pause lasts until someone
   resumes or cancels it.
2. Plan (and, when applying, perform) **provision / reactivate** for everyone
   entitled: create a Google account (temp password, change-on-first-login,
   recovery email = personal email), create the UniFi door user + assign the base
   access policy, then email the welcome message.
3. Plan (and, when applying, perform) **deprovision** for Wix-managed members no
   longer entitled by **suspending** (never deleting) both the Google and UniFi
   accounts. A future entitled cycle reactivates them.
4. Plan (and, when applying, perform) a retry of any welcome emails that failed to send.

Steps 2–4 touch Google only while `GOOGLE_PROVISIONING` is on, and send the
welcome email only while `WELCOME_EMAIL` is on — see
[Provisioning switches](#provisioning-switches).

The plan of each pass is saved so it's visible in the web dashboard (see the
**Plan** page), whether or not the pass applied it.

### Safety guards

Three checks stop a pass from acting on data that looks wrong. Each counts what
the pass would do before doing any of it, and if it fires, the pass withholds
that whole kind of action: the plan marks each one WITHHELD with the reason,
and the pass records an error (posted to Discord, if the bot is set up).

- **Mass creation:** a lost, empty, or wrong-path members database makes every
  entitled person look new, and a pass would create them all again: new Google
  accounts under fresh usernames, welcome emails, duplicate door users. If a
  pass plans more creations (new Wix members plus new role members) than
  `MAX_PROVISION_PER_PASS` (default 5) or 10% of the entitled members with
  rows, whichever is more, it creates none of them. If the members table has
  **no rows at all**, it creates nothing, however few are planned.
- **Mass suspension:** a bad Wix read (an empty or truncated order list) looks
  like everyone lapsed. If a pass plans more suspensions than
  `MAX_SUSPEND_PER_PASS` (default 5) or 10% of active members, whichever is
  more, or Wix returned no orders at all, it suspends none of them. An order
  with a **status doorman doesn't recognize** (a Wix enum change would read as
  "these people lapsed") makes the whole read untrusted: the pass suspends no
  one, however few are planned, and its error names the order ids and
  statuses. An end date that doesn't parse withholds nothing, since doorman
  reads it as open-ended (a CANCELED order keeps access), but the pass records
  an error naming the order.
- **Door PINs from waivers:** with `WAIVER_PIN_SYNC` on, a pass that would set
  more [door PINs from waivers](#door-pins-from-waivers) than
  `MAX_PROVISION_PER_PASS` or 10% of active members, whichever is more, sets
  none of them. A first backfill of existing members usually trips it, on
  purpose: look at who'd get one before applying them.

Before either guard, a pass has to read its sources. If Wix's orders, UniFi's
door users, or UniFi's user groups can't be read, the pass stops before
planning anything: it changes nothing, records a failed run (posted to Discord,
if the bot is set up), and leaves the last plan in place. A partial read would
make every role member, or every subscriber, look like they'd left.

When a guard fires, the Plan page says why and offers **Apply N withheld
creations anyway** (or suspensions, or **Set N withheld door PINs anyway**),
behind a confirmation. It runs a full sync
pass allowed to make up to that many: if the count has grown since (say Wix
added a member in between), the guard withholds them again and the page asks
again with the new count. The override is recorded in the audit log as
`plan.override`. This is also how a **first deployment** gets started: its
members table is empty, so the first pass withholds every creation until you
confirm them (or link existing accounts on the Links page first). The override
is only on the dashboard; `/doorman sync` in Discord points you there.

> **Upgrading:** the periodic pass is now read-only unless you opt in. A deployment that
> relied on automatic provisioning must run `doorman serve --mode=sync` (or set
> `RECONCILE_MODE=sync`). This replaces the old `DRY_RUN`/`--dry-run` flag.

A correlation row per person lives in a local SQLite store — the join table across
Wix, Google, and UniFi. Temp passwords are random, held only in memory, emailed once,
and **never persisted**.

**Manual members** (created via the web dashboard) are flagged `managed_by=manual`
and are structurally excluded from the deprovision diff — they are never
auto-suspended.

**Roles** come from UniFi Access **user groups**, and a group that carries the
base access policy (`UNIFI_BASE_ACCESS_POLICY_ID`) entitles its members just as
an active Wix subscription does:

- **Role members** (`managed_by=unifi`) are created automatically: each sync
  pass adds a member for every door user in a role group that doorman has no
  record of, linked to that door user (doorman never creates a door user for
  them). A manual member in a role group is converted to a role member.
- **Leaving every role group suspends them** on the next sync pass (door user
  deactivated, Google suspended), unless a Wix subscription still covers them.
  These count toward the mass-suspension guard. To revoke a role member's
  access, remove them from the group; deactivating their door user in the
  console is undone by the next pass, since they're still entitled.
- **Google is per role:** only roles listed in `UNIFI_GOOGLE_ROLES`
  (comma-separated, e.g. `Intern`) get a Google account and welcome email;
  every other role (e.g. "Wired Wizards Mentor") is door-only. A role member
  who drops out of every listed role has the Google account suspended but
  keeps door access. A member converted from manual keeps any Google account
  they already had.
- If the user groups can't be read, the sync pass doesn't run (see
  [Safety guards](#safety-guards)): nobody is created, converted, or suspended.

The dashboard shows a member's groups (roles and any plain groups) in the
members table's Plan column and on their detail page, and role members carry a
"role" badge.

**Family-plan dependents** (`managed_by=family`) ride on another member's
entitlement instead of having a Wix order of their own — see
[Family-plan dependents](#family-plan-dependents) below.

## CLI

```
doorman serve [--mode=viewer|check|sync]     # web dashboard (+ sync passes, in check/sync mode); default viewer
```

`doorman serve` is the only command. Its mode (`--mode`/`RECONCILE_MODE`)
decides whether it syncs and how — read-only, mutating, or not at all;
see [Run modes](#run-modes) below.

The CLI has no member/account-mutating subcommands — those live on the web
dashboard (see [Web dashboard](#web-dashboard) below).

## Run modes

`doorman serve` can run with no Wix/Google/UniFi credentials at all. What it's
allowed to do is an explicit, named **mode** — `--mode` (or `RECONCILE_MODE`)
— rather than something inferred from whichever env vars happen to be set:

| Mode | Credentials | Flock | Periodic loop | Mutates externals |
|---|---|---|---|---|
| `viewer` | ignored | no | none | never |
| `check` | required | yes | read-only pass | not automatically — a human can still trigger a full sync from the Plan page |
| `sync` | required | yes | full sync | yes |

**The default, when `--mode`/`RECONCILE_MODE` is unset, is always `viewer`** —
even if every Wix/Google/UniFi env var is set. Nothing about `serve` syncs
unless you explicitly ask for `check` or `sync`. An explicit `check`/`sync`
requires every one of the eight integration vars listed under
[Configuration](#configuration); missing any of them is a startup error, not a
silent downgrade to `viewer`.

`--apply`/`RECONCILE_APPLY` don't apply to `serve` at all — `--mode=sync` is the
only way to enable its mutating periodic loop.

```sh
WEB_ADDR=:8080 WEB_PASSWORD=... doorman serve                   # viewer (default): dashboard only, no credentials needed
WEB_ADDR=:8080 WEB_PASSWORD=... doorman serve --mode=check       # dashboard + read-only sync loop (needs credentials)
WEB_ADDR=:8080 WEB_PASSWORD=... doorman serve --mode=sync        # dashboard + full sync loop (needs credentials)
```

## Web dashboard

`doorman serve` serves a web dashboard showing every member's cross-system
status — Wix plan/entitlement (active, ending soon, canceled/paused), Google account
state (active/suspended), UniFi door access (active/deactivated, PIN/NFC/Touch Pass,
policy) — and flags problems: missing names/emails, no access method, drift between
systems (e.g. suspended in Google but still active in UniFi), Wix members never
provisioned, and orphaned Google/UniFi accounts with no matching member.

The status pages only ever read from the local SQLite store; they never call Wix,
Google, or UniFi themselves. That cross-system data is cached by the sync
engine's snapshot step, refreshed every pass. Two consequences:

- `doorman serve`'s [run mode](#run-modes) decides whether it also runs the
  periodic sync loop. In `check`/`sync` mode it runs in the same process
  as the dashboard — the common case for a single-server deployment; `check`'s
  loop is read-only, `sync`'s converges Google/UniFi.
- In `viewer` mode (the default) it serves **read-only**, ignoring any
  credentials that happen to be set, off whatever a `check`/`sync` `doorman
  serve` elsewhere already wrote to the database — useful for a secondary
  viewer with no third-party credentials at all, or to deliberately keep a
  dashboard passive. An explicit `check`/`sync` with only *some* of the
  integration vars set is a startup error rather than a silent partial
  sync.
- A `serve` process running in `check`/`sync` mode takes an exclusive `flock`
  on `$STATE_DB_PATH.lock` at startup, so at most one runs against a given
  database at a time. A second one fails fast at startup rather than racing
  the first; a `viewer`-mode `serve` takes no lock and isn't affected.

### Config page

The **Config** page lists the configuration the running process resolved at
startup: every setting's value and where it came from (an env var, the
default, a `--mode` flag, or a sandbox scenario). Secrets (`WIX_API_KEY`,
`UNIFI_BEARER_TOKEN`, `WEB_PASSWORD`, `DISCORD_BOT_TOKEN`, `HEARTBEAT_URL`,
`WAIVERFOREVER_API_KEY`) only say whether they are set, never their value.

### Plan page

In `check`/`sync` mode, the **Plan** page lets you drive sync passes from the
browser: **Run read-only check** kicks off a read-only pass (reads every system,
refreshes the dashboard, and records the pending actions — no mutations), and
**Run full sync** (behind a confirmation prompt) applies them, creating/
suspending real Google + UniFi accounts. A pass runs in the background and the
page polls itself until it finishes. Each pass's plan is stored, so the page also
shows a history of recent passes — read-only, applied, or otherwise — that you can
open to review what was pending at the time (those historical views have no
trigger buttons). In `viewer` mode the page still shows the last recorded plan,
but the trigger buttons are hidden. When a [safety guard](#safety-guards) withheld
actions on the latest pass, the page explains why and offers to apply them
anyway.

Note the asymmetry in `check` mode: the periodic loop only ever runs read-only
passes on its own, but **Run full sync** still performs a real, mutating
pass on demand — the mode governs the automatic loop, not a human manually
clicking the button. This is deliberate, not a bug: anyone holding the
dashboard password can already mutate members via the write actions described
below, so gating this one button specifically wouldn't add much. It's called
out here (and on the page itself) so it isn't a surprise.

### Diagnostics page

The **Diagnostics** page runs read-only connectivity probes against Wix,
Google Directory, UniFi Access, and (when [waivers](#signed-waivers) are on)
WaiverForever on demand — useful for confirming
credentials and network access are working without waiting for a full
sync pass. In viewer mode (no sync credentials) the page still
renders but has no "Run checks" button, since there's nothing local to probe
with.

### Audit log

The **Audit** page lists every change made to a member or account: who made it,
what it was, and when. A change made from the dashboard is recorded under the
dashboard login, and a `/doorman sync` from Discord under the Discord user. A
change a sync pass applies on its own (provision, suspend, reactivate, a UniFi
fix, a welcome email resent, and so on) is recorded as a **sync pass** (actor
`reconcile` in the database), one row per change, with the reason the plan
gave for it. A change an applied pass attempted and failed is marked
**failed**, and a safety guard holding changes back is marked **withheld**;
either is recorded once, when it starts, not on every pass. A read-only pass
writes no row.

A member's detail page shows that member's own rows in its **Activity**
section, newest first: the latest 25, with **show all** linking to
`/audit?member=<id>` for the rest. A row counts as the member's when its target
is the member's id or one of the Wix, Google or UniFi ids the member is linked
to now, which is how a Links page link or an unmatched-list restore shows up
there. Rows written under an id the member has since been unlinked from don't
appear, and neither does a failed creation, which is keyed on an email before
the member exists.

### Member detail page

A member's detail page carries the write actions that used to be the
`doorman members …` CLI. **Resend welcome email** (reset the Google password
and re-send the welcome message) works for any member — manual or Wix-managed —
and shows only once a Google account exists; resetting a password and
re-sending an email doesn't touch status or the entitlement diff, so it's safe
regardless of how the member is managed. **Edit** (name/personal email),
**Deprovision**/**Reactivate** (hand-suspend or restore Google + UniFi access,
bypassing the entitlement diff), and **Delete** (remove the row without
touching Google/UniFi) are manual-member-only (`managed_by=manual`, created via
**Add manual member**): a Wix-managed member has no equivalent hand-operated
suspend/reactivate — Wix drives their status through the entitlement diff
instead, and there's no local name/email to edit. Wix-managed members
additionally get **Add family member**, which provisions a brand-new
family-plan dependent tied to that member as sponsor (see
[Family-plan dependents](#family-plan-dependents) below). Any member tied to a
sponsor gets **Remove from family**, which clears the sponsor link: a family
dependent becomes a manual member and keeps its current access until you
deprovision or delete it, while a Wix member with a sponsor fallback falls
back to its own Wix plan alone, and the next sync pass suspends it if that
plan isn't active. Each action is
behind a confirmation prompt describing exactly what it will do.

### Links page

Accounts made before doorman existed (or by hand since) have no member row
pointing at them, so the same person can show up on the Problems page three times
over — an entitled Wix member, an orphan Google account, and an orphan door user —
and a sync pass would happily create duplicates alongside them.

The **Links** page proposes putting those back together. It pairs each unmatched,
entitled Wix member with the Google and/or UniFi orphan that looks like the same
person and asks you to confirm, in three tiers:

- **Email matches** — the addresses already agree, so confirming only records the
  existing accounts against a member row. Nothing is called out to Google or UniFi.
- **Name matches** — same name, different (or missing) email. Lower confidence, so
  check these first: confirming one corrects the UniFi user's email to the member's
  personal address (the one Wix has, and the one door users are supposed to carry)
  and then links. That edits a live door user, so it needs apply mode.
- **Family matches** — a Google/UniFi orphan sharing a last name with exactly one
  existing Wix-managed member ("sponsor"). Unlike the other two tiers, confirming
  one does *not* create a fresh Wix-matched row: it creates a `managed_by=family`
  dependent tied to the sponsor (see [Family-plan dependents](#family-plan-dependents)
  below). It never edits a live UniFi user, so it needs no apply mode.

The email/name tiers are always anchored on a Wix member — linking a Google
account to a door user with no entitlement behind it would create a member row
that is structurally exempt from auto-deprovisioning, so it's deliberately not
offered. Anything ambiguous (two people sharing a name, or a last name matching
more than one sponsor) is dropped rather than guessed. Linked rows are marked as
already welcomed, since the member has a working password already. Applying a
link needs the process that owns the state database; a credential-less viewer can
see the proposals but not confirm them.

### Dismissing canceled subscribers

A canceled Wix subscriber with no member row is listed on the Problems page as
"Canceled Wix subscriber, not linked". Those entries are rebuilt from Wix on every
sync pass, so they can't be deleted. When one needs no action (for example, an
old member whose accounts are long gone), **Dismiss** it, or use **Dismiss all
in this group**. A dismissed entry is hidden from the Problems groups and from the
Overview and Discord unmatched counts, but the Links page still matches against
it. Dismissed entries are listed at the bottom of the Problems page with a
**Restore** button.

Dismissing changes nothing in Wix, Google, UniFi, or the members table, and is
recorded in the audit log. Only this group can be dismissed: orphan Google and
door accounts always stay visible. A dismissal is cleared automatically once its
entry changes. If the person re-subscribes, the next sync pass provisions them as
usual.

It is gated by a single shared username/password (`WEB_USERNAME`/`WEB_PASSWORD`,
HTTP Basic Auth) — a deliberately simple v1; see
[#20](https://github.com/Cape-Fear-Makers-Guild/doorman/issues/20) for the planned
switch to Workspace-restricted Google OAuth. Run it behind a reverse proxy or on
a trusted LAN/VPN; it serves plain HTTP.

```sh
WEB_ADDR=:8080 WEB_PASSWORD=... doorman serve
```

### Clearing stale UniFi ids

"Stale UniFi id (not on controller)" means a member row points at a UniFi user the
controller doesn't have, for example a former member whose door user wasn't
moved to a new controller. Suspending or reactivating that member would fail on
the dead id. These aren't dismissable: the fix is to clear the id. The member's
detail page offers **Clear stale UniFi id**, which re-checks the controller
first, refuses if the user is there after all, and is recorded in the audit log.
It only changes doorman's own row; nothing on UniFi changes. To clear the whole
group at once, use **Clear all stale UniFi ids** on the Problems page. Its
confirmation breaks the group down by what happens next to each member's door
access. It re-checks every member against one controller listing, skips any whose
id the controller has (or that were relinked since the page loaded), and audits
each clear.

A clear removes the member from the stale group right away. It then starts a
read-only check pass (unless a pass is already running), which updates the rest
of the dashboard: for example, an active member then shows as missing a UniFi
account, and the Plan page shows the door user the next sync pass will give them.

After a clear, the member is treated like one that never had a door user:

- A suspended member is no longer flagged. If they come back (their own Wix
  plan renews, or **Reactivate** on a manual member), they get a door user in
  the same step. A family dependent that comes back needs its door user linked.
- An active member on their own Wix plan gets a door user on the next sync pass.
- A family dependent, or a manual member that's still active, shows "missing
  UniFi account" until you link or re-provision one.

Whenever doorman gives a member a door user, it first looks on the controller for
an unlinked user with the member's personal email and adopts it (reactivating it
and adding the base access policy alongside any others) instead of creating a
duplicate. The plan says which it will do ("will adopt existing UniFi user …" or
"will create a new UniFi user"). If two or more unlinked users have that email,
it does neither and the plan marks it WITHHELD until you remove or re-email the
extras in UniFi. The Links page doesn't offer such a user as a new family
dependent either, since it belongs to the member with that email. If the controller can't be listed, it creates nothing and reports an
error; for a member on their own Wix plan, the next sync pass tries again. A door
user another member already points at is never adopted or changed: if UniFi
refuses the create because that user has the email, doorman reports an error
naming the other member (likely the same person with two member rows) for you
to resolve.

### Family-plan dependents

Wix ties every order to a single purchaser, but some plans (a family membership,
say) cover more than one person. Doorman represents that with a **sponsor**: a
`managed_by=family` member has `sponsor_id` set to another member's id instead of
its own Wix order, and

```
entitled(dependent) := entitled(sponsor)
```

Every sync pass re-derives each dependent's entitlement from its sponsor's
current Wix entitlement and reactivates/suspends it using the exact same
Google/UniFi machinery as a direct member — deprovisioning logic doesn't fork in
two places. A sponsor must itself be `managed_by=wix`; if a dependent's sponsor
row is missing or no longer Wix-managed (deleted, unlinked, converted), the
dependent falls back to **not entitled** — suspended, flagged `sponsor_missing` on
its own Problems, rather than left orphaned-active with no sponsor.

A family dependent can be created two ways: by confirming a **family match** on
the Links page (adopting existing accounts that predate doorman or were made by
hand — see [Links page](#links-page) above), or by using **Add family member**
on an entitled Wix sponsor's own member detail page to provision a brand-new
dependent — someone who doesn't yet exist in Google/UniFi at all — directly. If
the sponsor isn't currently entitled when a new dependent is added, the
dependent is still created but starts suspended rather than briefly active.

The dashboard's **Families** page (`/families`) shows every sponsor with the
members whose access rides on them, flagging sponsors that aren't entitled (or
can't sponsor at all) and listing orphaned dependents whose sponsor row is
gone. It's read-only; filter it with `?q=` (name or email) and `?problems=1`.

### Signed waivers

With `WAIVERFOREVER_API_KEY` and `WAIVERFOREVER_TEMPLATE_ID` set, each sync
pass pulls every approved waiver for that WaiverForever template and matches
it to a member. This is the start of
[the waiver plan](docs/plans/waivers.md). So far the only change it makes in
UniFi is [door PINs](#door-pins-from-waivers) for members who have none, and
only with `WAIVER_PIN_SYNC` on; a missing waiver doesn't turn off anyone's door
yet.

- **Matching.** A member's waiver is found by email: their Wix login email,
  then each Wix contact email in order, then the member row's personal email,
  then their UniFi user's email. The first email with any waivers is the one
  used. When several members share that email (often a family), the waiver
  goes to the one whose name matches the name signed on it, or to no one.
- **Age.** A waiver counts only if its date of birth shows the signer was 18
  or older on the day they signed. A date of birth doorman can't read counts
  as not valid.
- **Family minors.** A family dependent with no valid waiver of their own is
  covered when a valid waiver from someone in their family lists them, by
  exact name, as a minor.
- **Member page.** The **Waiver** row shows *signed*, *covered as a minor*,
  *not valid* (signed under 18, or no readable date of birth), *exempt*, or
  *no waiver*, with the signing date, the email it matched on, and a link to
  the signed waiver in WaiverForever (which opens for anyone logged in there).
  The Links page's unmatched waivers link to theirs the same way.
- **Problems page.** Active members who need door access (entitled members,
  family dependents, role members, and manual members) are listed under
  **No signed waiver** when no waiver covers them, and under **Waiver not
  valid** when their only waivers were signed under 18 or have no readable
  date of birth. A minor on a parent's waiver who has since turned 18 is
  listed under **Covered as a minor but has turned 18**. Suspended members
  aren't listed. Each row says which emails were tried, or which waiver
  matched. These can't be dismissed; a manual waiver link or an exemption
  is how one is cleared without a new waiver.
- **Linking by hand.** The Links page's **Unmatched waivers** list shows
  every waiver whose signer matched no member, and every minor on a valid
  waiver who covers no member, as of the last pass. Each suggests members
  still needing a waiver whose name is within two letters of the one on the
  waiver ("Jon Smith" for John Smith); **Confirm** links it. A member page's
  **Link a waiver** offers the whole list, closest names first, to link a
  waiver as the member's own or as a minor listed on it. A manual link wins
  over email matching (and takes the waiver away from anyone who matched it
  by email), but the waiver still has to be valid. **Unlink** removes one.
- **Exemptions.** **Exempt from waiver** on a member page (with a reason)
  excuses them: they show *exempt* and are never flagged. **Remove
  exemption** undoes it. Links, unlinks, and exemptions are recorded in the
  audit log and change only doorman's own database. A linked entry leaves the
  Unmatched waivers list at once, and a linked or exempt member stops being
  suggested; the member's Waiver status and the Problems page catch up on the
  next sync pass (run a check from the Plan page to update them now).
- **Outages.** A failed pull, or one that returns fewer than half the waivers
  the last good pull held, is recorded as an error on the pass, and members
  keep the last good pull's results. Such a pass flags nobody new: members
  keep the waiver problems they already had, and a member who joined during
  the outage isn't listed until a good pull.
- **What's stored.** The waiver's id, signing date, signer's name and email,
  the names of the minors listed on it, and whether it's valid. The PIN, date
  of birth, and address are read during the pass and never stored or logged.

#### Door PINs from waivers

The waiver form asks for a door PIN. A member whose UniFi door user has **no
PIN** gets the one from their newest valid waiver, left-padded with zeros to
six digits (`4821` becomes `004821`): new members right after their door user
is created, and existing members who never had one. Doorman never changes a
PIN someone already has (UniFi would replace it without asking), and never
sets one for a minor covered by a parent's waiver or an exempt member: set
those by hand in UniFi.

- **`WAIVER_PIN_SYNC`** (default off) applies them. Off, the Plan page still
  lists each **Set door PIN from waiver** action, marked WITHHELD, so you can
  see who would get one before turning it on. The
  [safety guard](#safety-guards) caps how many one pass sets.
- **Unusable PINs.** A PIN that's empty, has letters, or is longer than six
  digits isn't sent: the member is listed on the Problems page under **Waiver
  PIN can't be used**. So is one UniFi refused. Our console refuses a PIN
  another user already has (even a deactivated one) with only "Server system
  error.", so doorman takes that as "already in use", remembers it, and
  doesn't try that waiver's PIN again. A newer waiver's PIN is tried as usual.
  Either way, set the member's PIN by hand in UniFi and the problem clears.
- **Outages.** PINs are never stored, so a pass that's using the last good
  pull (see Outages above) sets none.
- **What's recorded.** The plan and the audit log (`member.set_pin`) name the
  waiver a PIN came from, never the PIN.

The Diagnostics page checks the API key and that the template's most recent
approved waivers (or its sample waiver, before any are signed) have a field
with each title doorman reads (`Name`, `DOB`, `Email`, `Address`, and
`Select a six-digit numeric PIN number for door access`). If a field is
renamed in WaiverForever, set the matching `WAIVERFOREVER_FIELD_*` variable to
the new title; a failed check lists the titles it did find. Name, DOB, and
Email are required, so the check fails without them. A missing PIN or Address
field is only noted, since only door PINs from waivers (and, later, family
suggestions from addresses) need them.

### Trying the dashboard without credentials

`cmd/seed-testdb` populates a local SQLite file with realistic dashboard data
derived from the committed UniFi fixture — every "bad state" the audit tooling
checks for, plus a few cross-system drift scenarios (Google suspended but UniFi
still active, Wix unentitled but still active, a plan ending soon) and some
unmatched/orphan entries. It runs the real classification logic against the
fixture, so what's flagged is accurate, not hand-typed. Handy for exercising
`doorman serve` read-only with no Wix/Google/UniFi credentials at all:

```sh
go run ./cmd/seed-testdb                        # writes ./doorman.db (refuses to
                                                 # overwrite an existing file; add -force)
WEB_ADDR=:8080 WEB_PASSWORD=devpass STATE_DB_PATH=./doorman.db doorman serve
```

### Sandbox mode

Sandbox mode runs the whole of `doorman serve` (sync passes, every dashboard
write action, guard overrides, the Links page, the Discord bot) against
**fake** Wix, Google Workspace, UniFi Access, and Discord, with no credentials
and nothing that can reach production. It exists only in a binary built with
`-tags sandbox`; the shipped binary has no `--sandbox` flag and contains none
of the sandbox code (CI checks this).

```sh
deploy/run-sandbox.sh                        # default scenario, http://localhost:8090 (admin / devpass)
deploy/run-sandbox.sh first-deploy           # another built-in scenario
deploy/run-sandbox.sh my-world.json --mode sync   # a scenario file; extra args go to serve
```

That's shorthand for `WEB_ADDR=:8090 WEB_PASSWORD=devpass go run -tags sandbox
./cmd/doorman serve --sandbox --scenario <name>`; set `SANDBOX_PORT` to change
the port.

- A persistent **SANDBOX** banner tops every page, and the startup logs say so.
- It refuses to start if any real credential or endpoint is set
  (`WIX_API_KEY`, `GOOGLE_SA_JSON_PATH`, `UNIFI_BASE_URL`,
  `UNIFI_BEARER_TOKEN`, `DISCORD_BOT_TOKEN`, `WAIVERFOREVER_API_KEY`), so a
  run is never half real.
  `HEARTBEAT_URL` is ignored.
- It defaults to `check` mode (`viewer` is refused: it would run no passes).
- Without `STATE_DB_PATH` it uses a fresh, empty database in a temp
  directory. The fake world is rebuilt from the scenario on every start.

**Scenarios** describe the starting world (`--scenario`, or
`SANDBOX_SCENARIO`): a built-in name, a path to a JSON file, or `mirror`.

| Scenario | Starts with |
|---|---|
| `default` | A small makerspace with a bit of everything: clean members, a plan ending soon, cross-system drift, a lapsed member still active (and their family dependent), role members, a new sign-up, orphan accounts, and a Links candidate. |
| `first-deploy` | Wix, Google, and UniFi full of existing members, and an empty database: the mass-creation guard withholds everything until you link or override. |
| `unifi-outage` | Wix members and role members. Set UniFi to unreachable on the Sandbox page and run a sync: the pass fails and changes nothing, instead of planning to suspend every role member. |
| `wix-anomalies` | An order with a status doorman doesn't recognize, which withholds every suspension, and a CANCELED order whose end date doesn't parse, which keeps access but is recorded as an error. |
| `empty` | Nothing at all. Add sign-ups from the Sandbox page. |
| `waivers` | Signed waivers from a fake WaiverForever: matches by login and contact email, an underage signer, an unreadable date of birth, shared family emails, minors on a parent's waiver, role members with and without a waiver, a revoked waiver, and a waiver that matches no one. |
| `waiver-pins` | Door PINs from waivers with `WAIVER_PIN_SYNC` on: members with and without a PIN, a PIN with letters, a PIN another user already has, a minor, and a new sign-up, enough to trip the PIN safety guard. |
| `mirror` | The fake world built from the database itself: point `STATE_DB_PATH` at a **copy** of a real or seeded database, and the first pass plans (roughly) nothing. |

The built-in scenarios live in
[`internal/sandbox/scenarios/`](internal/sandbox/scenarios); a scenario file
mostly lists `people`, each with optional `wix`, `google`, `unifi`,
`member`, and `waiver` blocks (see `internal/sandbox/scenario.go` for every field). Dates
are relative (`"ends_in_days": 5`), so a scenario means the same thing
whenever it's loaded. Scenario settings (`workspace_domain`,
`google_roles`, `max_provision_per_pass`, …) fill in whatever env leaves
unset; a set env var wins.

To try a change against a copy of the latest production backup (on the host
that has `deploy/backups/`), run `deploy/sandbox-from-backup.sh`. It unpacks
the newest backup into a temp directory and serves it with `--scenario
mirror`; the copy is deleted when the script exits. Give it production's
switches (e.g. `WELCOME_EMAIL=off ./sandbox-from-backup.sh`) so the first
pass matches what production would plan.

The dashboard's **Sandbox** page changes the fake world between passes:

- **Clock**: move the fake clock forward or reset it. A CANCELED order lapses
  once its paid-through date passes, and plans enter the ending-soon window.
  When the clock carries an ACTIVE order past its end date, the page asks
  whether the member renewed (+1 month or +1 year) or didn't (the order
  becomes CANCELED and lapses on the next pass). Until you answer, Wix still
  says ACTIVE, so doorman keeps them entitled.
- **Wix**: add a sign-up; change an order's status or end date.
- **Google** / **UniFi**: add accounts doorman didn't create, suspend or
  deactivate them, move door users in and out of user groups (roles).
- **Failures**: Wix returns zero orders (trips the mass-suspension guard),
  Wix/Google/UniFi return errors or are unreachable, Google answers 409 to
  every create, welcome emails fail, WaiverForever errors or returns a single
  waiver (trips the waiver pull guard).
- **Discord**: run `/doorman status`, `check`, and `sync` as the bot; replies
  and pass reports show up in the Discord outbox.
- **Outboxes**: the welcome emails the fake mailer captured (with the
  temporary password, which exists only in memory) and the call log of
  everything the fakes were asked to do.

## Discord bot

`doorman serve` can also run a Discord bot, so the guild's private ops channel
can ask Doorman how it's doing without anyone opening the dashboard, and hears
about each sync pass that changes something or fails (see
[Pass reports](#pass-reports)). It's
**opt-in**: set `DISCORD_BOT_TOKEN`, `DISCORD_GUILD_ID`, and `DISCORD_CHANNEL_ID`
together to get a bot, and leave them empty for none.

A partial configuration starts **no** bot rather than one with half its access
controls applied, and logs which settings are missing. It is never a reason for
`serve` to fail: the dashboard and the sync loop are the job, and a chat
integration must not stand between the door system and starting up.

The bot is a **gateway client** — it opens an outbound WebSocket to Discord and
keeps it open. There is no inbound port, public URL, or tunnel involved, so the
same binary works from a laptop and from the on-prem box behind the shop's NAT.
It identifies with **no intents at all**: it can answer slash commands and
nothing else, and cannot read channel messages even by accident.

Like the dashboard, it reads the local SQLite store through a read-only view
(`discord.Store`, five list methods), so `/doorman status` can't change member
state: that's enforced by the type rather than promised in a comment. It never
calls Wix, Google, or UniFi itself. Its one write capability is starting a
sync pass (`/doorman check` and `/doorman sync`), through a separate, narrow
`discord.Sync` handed to it in `cli/serve.go`: the same runner the dashboard's
Plan page buttons use, plus the audit log.

A Discord problem can't take the door system with it. A failed connection is
retried with capped exponential backoff (2s up to 5m) rather than giving up —
discordgo only auto-reconnects *after* one successful connect, so without that
a network blip at boot, which is the normal case on a box that starts before
its WAN link, would leave the bot dead until someone restarted the service. If
the bot fails or panics anyway, the dashboard and sync loop carry on.

### Who can run the commands

Discord has no way to *install* an app into a single channel — installation is
always guild-wide — so Doorman enforces the restriction itself, in two layers.

**`DISCORD_CHANNEL_ID` is the one that matters most, and it is fail-closed.**
The bot answers only in that channel and refuses everything else — and because
Discord ids are globally unique, no channel anywhere can collide with it.

**`DISCORD_GUILD_ID`** registers the commands against that one guild, where they
appear instantly rather than taking up to an hour to propagate, and the bot
refuses interactions arriving from any other guild.

Since the bot only starts when both are set alongside the token, there is no
configuration in which it runs unscoped. Commands are additionally restricted to
guild contexts, so they can't be run in a DM with the bot.

Within the configured channel, every command is answerable by anyone who can
see that channel, and the reply is visible to everyone in it — so make it a
private ops channel. That includes `/doorman sync`, which applies changes to
Google and UniFi, just like the dashboard's **Run full sync** button is open to
anyone with the dashboard password. **Server Settings → Integrations → doorman** can restrict
it further by role; that's Discord-side configuration Doorman can't see or
enforce, which is why the channel gate lives in the code as well. `/doorman status`
and `/doorman sync` replies carry counts and sync-pass statistics, never member
names, emails, or plan details. `/doorman check` and [pass reports](#pass-reports)
do name members (never emails), which is one more reason the channel should be private.

### Commands

Everything lives under one namespaced command, `/doorman`, so Doorman's surface
stays together in Discord's picker as more subcommands land.

| Command | What it does |
|---|---|
| `/doorman status` | Bot uptime + gateway latency + build, the process's [run mode](#run-modes), the last sync pass (when, read-only vs applied, what it did, how many actions are pending), and member/problem counts |
| `/doorman check` | Starts a read-only check, the same as the dashboard's **Run read-only check**. Changes nothing. |
| `/doorman sync` | Starts a full sync pass, the same as the dashboard's **Run full sync**: it applies changes to Google and UniFi, even in `check` mode (the mode only governs the periodic loop). Recorded in the audit log with the Discord user as the actor. |

`/doorman check` and `/doorman sync` reply straight away with whether the pass
started; if one is already running, nothing new starts and the reply says so.
When the pass ends, the bot edits that reply into a short summary: counts, and
how many errors there were. A check's summary also lists who a full sync would
change and why (for example, who it would suspend because their membership
ended), linked to their Wix subscription when `WIX_SITE_ID` is set. A pass that outlasts Discord's 15-minute window
for editing a reply gets its summary posted as a new message instead. In
`viewer` mode both commands say this process can't run passes. The detailed
[pass report](#pass-reports) is still posted separately when the pass changed
something or failed.

### Pass reports

In `check` and `sync` mode, the bot also posts to the channel after a sync
pass, whether scheduled or started from the dashboard or Discord, but only when there's something
new to say: at most one message per pass, and none at all for a pass that
matches the last one. Each pass is compared with the previous pass **of the
same mode**, as recorded in the database, so a restart doesn't repeat the last
report.

- **Applied pass:** lists what it actually did: who was provisioned,
  reactivated, suspended, or repaired, and why. Actions that failed or were
  withheld aren't listed as done; they show up as errors.
- **Read-only pass:** lists what is **now pending** and what is **no longer
  pending** compared with the previous read-only pass, and says when the plan
  has become empty.
- **Errors** (including a pass that failed outright, e.g. the Wix read, and
  actions withheld by a safety guard) are posted when they first appear and
  when the set of errors changes, and a **recovered** message is posted once
  when a pass is clean again. An error that persists unchanged isn't
  re-posted every poll interval. When a [safety guard](#safety-guards) fires,
  the message leads with how many creations, suspensions, or door PINs it withheld and a
  link to the Plan page (set `DASHBOARD_URL` for the link to work), where they
  can be applied anyway.

Each list shows up to 15 entries, then "+N more"; the dashboard's Plan page has
everything. In the action lists, people are identified by name only (or Wix
member id if they have no name), never email. Each name links to the member's
Wix subscription (built from `WIX_SITE_ID`), which is where the reason for the
action can be checked. Error lines are the same text the dashboard shows, which
identifies the member by email where that's all the error has.
Family members link to their sponsor's subscription; people with no
subscription at all aren't linked.

Posting never holds up a pass: reports are queued (up to 32, dropping the
oldest if Discord is unreachable for long enough to fill the queue) and sent in
order on their own goroutine. A network error or 5xx is retried three times
over about a minute, on top of discordgo's own handling of rate limits and
502s. Other 4xx responses (a bad token, a missing channel permission) aren't
retried. Each retry is logged as a warning and each lost report as an error.
Because each report only describes what changed since the previous pass, a
lost report is not re-sent later.

A pass that fails outright is recorded in run history as **failed**. The
dashboard and `/doorman status` show its error, and take counts and pending
actions from the latest pass that completed.

### Setting one up

1. At <https://discord.com/developers/applications>, **New Application** →
   **Bot** → **Reset Token**, and copy the token. Leave every privileged
   intent **off**; the bot doesn't use any.
2. **Installation** → enable the `applications.commands` and `bot` scopes, and
   use the generated install link to add it to the guild. `/doorman status` needs **no
   permissions at all** — interaction replies go out through the interaction's
   own webhook token and bypass channel permission checks — but
   [pass reports](#pass-reports) need **View Channel, Send Messages, and Embed
   Links** in the ops channel. If the channel is private, the bot's server-wide
   role doesn't reach into it: add the bot (or its role) under **Edit Channel →
   Permissions**. The bot checks this when it connects and logs a warning naming
   what's missing; without it, each report fails with a 403, which is logged
   and not retried.
3. With Developer Mode on, right-click the server → **Copy Server ID**, and
   right-click the ops channel → **Copy Channel ID**.
4. Run `serve` with all three set. Guild-scoped commands register immediately,
   so `/doorman status` is usable as soon as the log says `discord: ready`:

```sh
go run ./cmd/seed-testdb -force -db-path ./doorman.db   # synthetic data; no credentials needed
WEB_ADDR=:8080 WEB_PASSWORD=devpass STATE_DB_PATH=./doorman.db \
  DISCORD_BOT_TOKEN=... DISCORD_GUILD_ID=... DISCORD_CHANNEL_ID=... doorman serve
```

Commands are registered as a wholesale overwrite on every start, so they're
idempotent across restarts and a command dropped from the code disappears from
Discord on the next one. They're deliberately *not* torn down on shutdown —
they're per-application state, and unregistering would make every restart a
window where `/doorman status` doesn't exist.

## Configuration

All config comes from the environment; required values are validated at startup.

| Env var | Req | Notes |
|---|---|---|
| `WIX_API_KEY` | ✅ | `Authorization` header value |
| `WIX_SITE_ID` | ✅ | `wix-site-id` header; also builds the member detail page's "open in Wix" link |
| `GOOGLE_SA_JSON_PATH` | ✅ | path to the mounted service-account key |
| `GOOGLE_IMPERSONATE` | ✅ | admin to impersonate (domain-wide delegation) |
| `WORKSPACE_DOMAIN` | ✅ | e.g. `cfmakers.com` |
| `UNIFI_BASE_URL` | ✅ | `https://<console-ip>:12445` |
| `UNIFI_BEARER_TOKEN` | ✅ | UniFi Access API token |
| `UNIFI_BASE_ACCESS_POLICY_ID` | ✅ | policy assigned on create. Validated against the controller at startup and every pass: sync mode refuses to start on an invalid id, and while it is invalid no door users are created or repaired |
| `UNIFI_GOOGLE_ROLES` | – | comma-separated role names (UniFi user groups carrying the base policy) whose role members also get a Google account, e.g. `Intern`; case-insensitive. Default empty: every role is door-only. See [Roles](#how-it-works). |
| `UNIFI_TLS_PIN_CERT_PATH` | – | PEM file holding the console's own certificate; doorman connects only when the console presents exactly it. See [Pinning the UniFi console certificate](#pinning-the-unifi-console-certificate). |
| `UNIFI_TLS_INSECURE_SKIP_VERIFY` | – | `true` turns certificate checking off entirely, for a lab console. Logs a warning on every start; can't be combined with `UNIFI_TLS_PIN_CERT_PATH`. The old `UNIFI_TLS_INSECURE` is refused at startup. |
| `UNIFI_CONSOLE_URL` | – | the human-facing UniFi Access console, e.g. `https://unifi.ui.com/consoles/<console-id>` — distinct from `UNIFI_BASE_URL`'s API endpoint. Powers the member detail page's "open in UniFi Access" link; omitted entirely if unset. |
| `STATE_DB_PATH` | – | default `/data/doorman.db` |
| `POLL_INTERVAL` | – | default `10m` |
| `RECONCILE_MODE` | – | `viewer`, `check`, or `sync` — see [Run modes](#run-modes). Default `viewer`, even with credentials set. Same as `--mode`. |
| `LINKS_APPLY` | – | let the `/links` page correct a UniFi user's email when confirming a name-matched link, without enabling `RECONCILE_MODE=sync`'s autonomous loop; default `false`. Implied by `RECONCILE_MODE=sync`. |
| `GOOGLE_PROVISIONING` | – | `on`/`off`, default `on`. Off runs the loop UniFi-only — see [Provisioning switches](#provisioning-switches). |
| `WELCOME_EMAIL` | – | `on`/`off`, default `on`. Off sends no welcome email and never resets a password to retry one — see [Provisioning switches](#provisioning-switches). |
| `LOG_LEVEL` | – | `debug`/`info`/`warn`/`error` (default `info`) |
| `WEB_ADDR` | `serve` only | e.g. `:8080`. Required for `doorman serve`; unset elsewhere. |
| `WEB_USERNAME` | – | Basic Auth username for the dashboard, default `admin` |
| `WEB_PASSWORD` | `serve` only | Basic Auth password for the dashboard |
| `WEB_ENDING_SOON_DAYS` | – | days out a canceled-but-entitled Wix order is flagged "ending soon", default `14` |
| `MAX_SUSPEND_PER_PASS` | – | mass-suspension guard floor, default `5`: a pass may suspend this many members (or 10% of active members, whichever is more); beyond that, or if Wix returns zero orders, suspensions are withheld and the pass records an error. See [Safety guards](#safety-guards). |
| `MAX_PROVISION_PER_PASS` | – | mass-creation guard floor, default `5`: a pass may create this many members, new Wix members and role members together (or 10% of entitled members with rows, whichever is more); beyond that, or if the members table is empty, creations are withheld and the pass records an error. See [Safety guards](#safety-guards). |
| `DASHBOARD_URL` | – | the dashboard's URL as people reach it, e.g. `https://doorman.<tailnet>.ts.net`. Lets Discord messages link to the Plan page; unset, they name the page without a link. |
| `DISCORD_BOT_TOKEN` | – | bot token from the Discord developer portal. See [Discord bot](#discord-bot). |
| `DISCORD_GUILD_ID` | – | the guild the bot serves: commands register there instantly (rather than globally, which takes up to an hour) and interactions from other guilds are refused. |
| `DISCORD_CHANNEL_ID` | – | the one channel the bot answers in; it refuses every other channel. |
| `WAIVERFOREVER_API_KEY` | – | WaiverForever API key (Settings → API in WaiverForever). With `WAIVERFOREVER_TEMPLATE_ID`, turns on [signed waivers](#signed-waivers); set both or neither. Treat it as a secret. |
| `WAIVERFOREVER_TEMPLATE_ID` | – | the WaiverForever template whose approved waivers are pulled. |
| `WAIVERFOREVER_FIELD_NAME`, `_DOB`, `_EMAIL`, `_ADDRESS`, `_PIN` | – | the waiver template's field titles, if they differ from `Name`, `DOB`, `Email`, `Address`, and `Select a six-digit numeric PIN number for door access`. Matched case-insensitively. |
| `WAIVER_PIN_SYNC` | – | `on` sets a door PIN from the member's waiver for UniFi door users with no PIN; default `off`, which only plans them. See [Door PINs from waivers](#door-pins-from-waivers). |
| `HEARTBEAT_URL` | – | dead-man's-switch ping URL, e.g. a healthchecks.io check. In `check`/`sync` mode, each scheduled sync pass that finishes with no errors GETs it; failed passes send nothing. A failed ping is logged and ignored. Unset: no pings. Treat it as a secret. See [Heartbeat](#heartbeat). |

The three `DISCORD_*` rows are needed **together** — set all three to get a bot,
leave them empty for none. See [Discord bot](#discord-bot).

The eight ✅ rows above are only required in `check`/`sync` mode (see
[Run modes](#run-modes)); `viewer` mode (the default) ignores them entirely,
set or not. Secrets must never be logged. See [.env.example](.env.example).

### Heartbeat

Everything else that reports on Doorman (the dashboard, the Discord bot) runs on
the same box. If that box loses power or network, the container crash-loops, or
the sync loop hangs, they all go quiet together, which looks just like "nothing
changed". Set `HEARTBEAT_URL` to have an outside service notice instead.

After every scheduled sync pass that finishes with no errors (`check` or `sync`
mode; `viewer` runs none), Doorman sends a `GET` to `HEARTBEAT_URL`. A pass with
errors sends nothing, and neither does a pass you start from the dashboard or
Discord. The heartbeat is a slow catch-all, not an error alarm: the Discord bot
already reports each failed pass in detail as it happens. The outside service
alerts once it has gone too long without a *successful* pass, whatever the
reason: the box or container is down, the loop is hung, or passes keep failing.
A ping is best effort with a 10s timeout: a failure is logged without the URL
and never fails the pass.

With [healthchecks.io](https://healthchecks.io): create a check, set its
**Period** to `POLL_INTERVAL` (10 minutes by default) and its **Grace** to how
long you're willing to go without a successful pass (an hour or two rides out
brief Wix/Google/UniFi hiccups), and copy its ping URL
(`https://hc-ping.com/<uuid>`) into `HEARTBEAT_URL`. You'll hear once when it
goes down and once when successes resume.

### Provisioning switches

Two switches decide what the sync loop does to Google. Both default to
`on`, which keeps the behavior described in [How it works](#how-it-works).

- **`GOOGLE_PROVISIONING=off`** runs Doorman UniFi-only on purpose. A new
  member gets a row and a UniFi door user, and no Google account. The loop
  never creates, suspends, reactivates, or resets the password of a Google
  account. Members who already have one keep it untouched, and the Plan page
  says so on their suspend/reactivate rows. "Missing Google account" is no
  longer reported as a problem. Google credentials are still required, because
  the snapshot still reads the directory (read-only) to report orphans and drift.
- **`WELCOME_EMAIL=off`** stops the welcome email. A new member is stored as
  already welcomed rather than left pending. No pass resets a password to retry
  a welcome, and the Plan page lists no "Resend welcome email" actions. Members
  who were already pending stay pending until the switch is turned back on.
  The member page's **Resend welcome email** button still works on demand.

The welcome email delivers a Google login, so it is only sent when both
switches are on. `WELCOME_EMAIL=on` with `GOOGLE_PROVISIONING=off` sends
nothing, and `serve` logs an error at startup saying so. In `check`/`sync`
mode, the startup log line lists the live integrations, e.g.
`"integrations":"wix, unifi, google, welcome_email"`.

`GOOGLE_PROVISIONING` governs the sync loop only. The dashboard's
create-member and add-dependent forms still create a Google account when you
tick "with Google". They do honor `WELCOME_EMAIL=off`: the account is created,
no email is sent, and the member is marked welcomed.

## UniFi Access setup

Generate the API token in the UniFi Access settings UI at
`https://<BASE_URL>/access/settings/system`. The token is shown once at creation —
copy it into `UNIFI_BEARER_TOKEN` then.

Doorman's full sync creates door users, assigns the base access policy, and
deactivates/reactivates users as entitlement changes. Its token needs:

| Permission | Level |
|---|---|
| People & Groups | **Edit** |
| Access Policy | **View** |
| everything else (Visitor, Credentials, Locations, Device, System Log, Webhooks, API Server) | None |

Doorman never creates or modifies policies — Access Policy View is only needed to
resolve policy names and reference the base policy by id. The only PIN a sync
pass ever sets is a door PIN from a member's waiver, for a door user with no PIN,
and only with `WAIVER_PIN_SYNC` on (see
[Door PINs from waivers](#door-pins-from-waivers)); it never changes or removes
one.

`UNIFI_BASE_ACCESS_POLICY_ID` is the policy's opaque id, not its display name. List
policies (id + name) with:

```sh
curl -sk -H "Authorization: Bearer $UNIFI_BEARER_TOKEN" \
  "$UNIFI_BASE_URL/api/v1/developer/access_policies"
```

### Pinning the UniFi console certificate

The bearer token opens doors, so doorman must not send it to anything that
merely claims to be the console. Ordinary TLS verification can't work here: the
console's certificate is signed by a private `UniFi-Access-CA` that it doesn't
send, and it carries no subject alternative names, so Go has no hostname to
match it against. Instead doorman **pins** the certificate: set
`UNIFI_TLS_PIN_CERT_PATH` to a PEM copy of it, and doorman connects only when
the console presents exactly that certificate. Anything else fails closed, with
an error naming the presented certificate's SHA-256 fingerprint.

Fetch it from a machine that reaches the console, **on a network you trust**
(you are deciding, once, which certificate to believe):

```sh
cd deploy
openssl s_client -connect <console-ip>:12445 </dev/null 2>/dev/null \
  | openssl x509 -outform PEM > secrets/unifi-console.pem
openssl x509 -in secrets/unifi-console.pem -noout -subject -enddate -fingerprint -sha256
```

Compare the fingerprint against the console's certificate as the UniFi UI or
another trusted machine shows it. `deploy/secrets/` is gitignored, and the
compose file mounts the file read-only at `/secrets/unifi-console.pem`.

If the console's certificate changes (a factory reset, a reinstall, or a
certificate you upload yourself), every UniFi call fails with "does not match the
pinned certificate". Fetch the new one the same way. To roll over without an
outage, put both certificates in the one file; doorman accepts any certificate
the file holds.

For a lab console where none of this matters,
`UNIFI_TLS_INSECURE_SKIP_VERIFY=true` turns checking off entirely. Doorman logs a
warning about it on every start.

## Google Workspace setup

Doorman uses a **GCP service account with domain-wide delegation** (DWD) to manage
Workspace users without requiring interactive OAuth logins.

### 1. Create a GCP project and service account

1. Go to [console.cloud.google.com](https://console.cloud.google.com) and create or select a project.
2. Navigate to **APIs & Services → Library** and enable the **Admin SDK API**.
3. Navigate to **IAM & Admin → Service Accounts → Create Service Account**.
   - Name it something like `doorman`.
   - Skip the optional IAM role and user-access steps — this account needs no GCP permissions.
4. Click the new service account → **Keys → Add Key → Create new key → JSON**.
   The JSON file downloads automatically; this is your `GOOGLE_SA_JSON_PATH`.
5. Click **Edit** on the service account → check **Enable Google Workspace Domain-wide Delegation** → Save.
   Note the **OAuth Client ID** (a long numeric string shown on the service account detail page).

> **Why no GCP IAM roles?** The Admin SDK is a Workspace API, not a GCP resource.
> GCP IAM controls Cloud Storage, BigQuery, Compute, etc. — it has no effect on
> Workspace user data. All access is controlled by the DWD scopes below.

### 2. Grant domain-wide delegation scopes in Google Workspace

1. Go to [admin.google.com](https://admin.google.com) → **Security → Access and data control → API controls → Domain-wide delegation**.
2. Click **Add new** and enter the OAuth Client ID from step 1.
3. Add the following scopes (comma-separated):

| Use | Scope |
|---|---|
| Full doorman sync | `https://www.googleapis.com/auth/admin.directory.user` and `https://www.googleapis.com/auth/gmail.send` |

### 3. Set environment variables

```sh
GOOGLE_SA_JSON_PATH=/path/to/downloaded-key.json
GOOGLE_IMPERSONATE=admin@cfmakers.com   # a real Workspace admin account in your domain
```

`GOOGLE_IMPERSONATE` is the account the service account impersonates. Use a dedicated
automation admin (e.g. `tech@cfmakers.com`) in production so that audit logs clearly
show automated actions and the service doesn't break if a personal account changes.

### 4. Verify

Start doorman in `check` mode and press **Run checks** on the
[Diagnostics page](#diagnostics-page). It probes Wix, Google, and UniFi with the
configured credentials and changes nothing.

## Develop

```sh
go build ./...     # build
go test ./...      # unit + client + reconcile tests
go vet ./...
```

## Deploy

```sh
cd deploy
cp ../.env.example .env        # fill in secrets
mkdir -p secrets && cp /path/to/sa.json secrets/sa.json
# the console's certificate (see "Pinning the UniFi console certificate")
openssl s_client -connect <console-ip>:12445 </dev/null 2>/dev/null \
  | openssl x509 -outform PEM > secrets/unifi-console.pem
docker compose up -d --build
```

The container is distroless, static, non-root, read-only root FS with a writable
`/data` volume. It makes outbound connections to UniFi on the LAN (`:12445`), Wix,
and Google, but the dashboard is reachable **only over Tailscale**, not from the LAN.

### Tailscale access

The compose file runs a `tailscale` sidecar, and doorman shares its network
namespace. No port is published on the host, and doorman listens on
`127.0.0.1:8080` only. The single way in is `tailscale serve`
(`deploy/tailscale/serve.json`), which terminates HTTPS and proxies to doorman:

```
https://doorman.<your-tailnet>.ts.net
```

One-time setup:

1. In the Tailscale admin console, enable **MagicDNS** and **HTTPS certificates**.
2. Add a tag for the node, e.g. `tag:doorman`, and an ACL/grant that lets only
   the people who should see member data reach `tag:doorman` on port 443.
   Being on the tailnet shouldn't by itself grant access to the dashboard.
3. Create an auth key that is **tagged** (`tag:doorman`) and **not ephemeral**,
   and put it in `deploy/.env` as `TS_AUTHKEY`. A tagged node's key doesn't
   expire. An ephemeral node would be removed from the tailnet while it's down.

The auth key is only used the first time, to register the node. After that the
node's own credentials live in the `tailscale-state` volume, so the key can be
single-use with a short expiry, and you can remove it from `.env`. Deleting that
volume (e.g. `docker compose down -v`) means registering again with a new key.

Notes:

- Use the full `.ts.net` name. The short `doorman` name resolves over MagicDNS,
  but the certificate doesn't cover it.
- The first HTTPS request can take a few seconds while the certificate is issued.
  It renews automatically. The hostname appears in public Certificate
  Transparency logs, which reveals the name only, not access.
- doorman's network belongs to the `tailscale` container. If that container is
  recreated, recreate doorman too, which `docker compose up -d` does.
- Don't set `TS_EXTRA_ARGS=--accept-routes` if a subnet router on the tailnet
  advertises the LAN subnet. doorman's UniFi traffic would then go through
  the tailnet instead of the LAN.
- `deploy/docker-compose.demo.yml` (seeded demo data, no credentials) still
  publishes `:8080` directly for local use.

### Querying the database

`deploy/sqlite-shell.sh` opens `sqlite3` on the live database while doorman keeps
running. It runs in the `backup` service's image, so the host needs no `sqlite3`.
It opens **read-only** unless you pass `--write`.

```sh
cd deploy
./sqlite-shell.sh                                     # interactive
./sqlite-shell.sh "SELECT status, count(*) FROM members GROUP BY 1"
./sqlite-shell.sh -header -column "SELECT * FROM reconcile_runs ORDER BY id DESC LIMIT 5"
./sqlite-shell.sh --write                             # careful: doorman is live
```

The database runs in WAL mode, so reads never block doorman's writes. With
`--write`, doorman waits up to 5s (`busy_timeout`) for your write to finish.
Don't leave a `BEGIN` open in the shell: doorman's writes fail after that 5s.

### Backups

The `backup` service in `deploy/docker-compose.yml` takes a consistent live copy
of the database every `BACKUP_INTERVAL` (default `24h`) and keeps the newest
`BACKUP_KEEP` (default `14`). Each copy passes `PRAGMA integrity_check` before it
is kept. Backups land in `deploy/backups/doorman-<UTC timestamp>.db.gz` as plain
files, owned by uid 65532 and group `BACKUP_GID` (default `1000`, your host
user's group, so you can list and copy them without `sudo`) with mode 660,
because they hold member data. Set these variables in `deploy/.env` to change them. Restarting the service doesn't take
an extra backup: the next one is timed from the newest existing file.

```sh
docker compose run --rm backup once                   # take one now
docker compose logs backup                            # see what it's been doing
```

To restore, stop doorman, then restore a file from `deploy/backups/` by name:

```sh
docker compose stop doorman
docker compose run --rm backup restore doorman-20261117T030000Z.db.gz
docker compose start doorman
```

`restore` refuses to run while a `check`/`sync` doorman holds the database lock.
It keeps the database it replaces as `doorman.db.pre-restore-<timestamp>` in the
data volume.

### Moving to a new host

The database is the only state, so a move is a backup and a restore:

1. On the new host, clone the repo and copy over `deploy/.env` and
   `deploy/secrets/` (`sa.json` and `unifi-console.pem`). Make sure it can reach
   `UNIFI_BASE_URL`.
2. On the old host, stop doorman **before** starting the new one. The database
   lock only works within one host, so two hosts in `sync` mode would both make
   changes, and a shared Discord bot token would answer twice. Then take a final
   backup:
   ```sh
   docker compose stop doorman && docker compose run --rm backup once
   ```
3. Copy that `deploy/backups/doorman-*.db.gz` to `deploy/backups/` on the new host
   (your user can read it if its group matches `BACKUP_GID`; otherwise use
   `sudo`. The backup container fixes the ownership of files you copy in), then:
   ```sh
   docker compose build
   docker compose run --rm backup restore doorman-<timestamp>.db.gz
   RECONCILE_MODE=viewer docker compose up -d     # check the dashboard first
   ```
4. Once the dashboard shows the history and members you expect, bring it up in
   the mode you normally run (`check`, then `sync`). Run `docker compose down`
   on the old host so it can't come back with `restart: unless-stopped`.

## Build sequence

Phased rollout (each phase runs via its own CLI verb before the daemon exists):

1. `reconcile-once` (read-only, the default) prints the entitled set + plan (no writes).
2. Google provisioning + welcome email, read-only first, then `--apply` on a test account.
3. UniFi create/deactivate + base policy on a test door user.
4. Full `ReconcileOnce` + manual guard + welcome retry; `run` daemon; deploy.

## License

Doorman is licensed under the **GNU Affero General Public License v3.0 or later**
(AGPL-3.0-or-later). See [LICENSE](LICENSE) for the full text; each source file
carries an `SPDX-License-Identifier` header.

The AGPL's §13 network-use clause means that if you run a modified version of
Doorman and let others interact with it over a network, you must offer them the
corresponding source. All third-party dependencies are permissively licensed
(Apache-2.0, BSD-2-Clause, BSD-3-Clause, MIT, ISC, MPL-2.0) and compatible with this license;
they remain under their own terms.
