# Plan: Discord-native family member linking from waivers

Audience: an implementing agent. Read `CLAUDE.md` first (no new member-mutating CLI
subcommands; "sync pass" / "full sync" in user-facing text, "reconcile" in code;
sandbox scenarios and screenshots for any feature or UI change; templ files need
`go tool templ generate ./...` and the generated `_templ.go` committed).

## Problem

When a new adult on a Family Membership signs the WaiverForever liability waiver,
Doorman currently has no direct Wix order for them (Wix ties every subscription to a
single purchaser). Today, linking them as a family dependent requires visiting the web
dashboard — which almost nobody on the team checks. Everyone interacts with Doorman in
Discord.

We want a Discord-native workflow that:

1. Detects newly signed, unmatched adult waivers during sync passes and either:
   - flags a **possible name/email mismatch for an existing waiverless member** (linking
     directly to both the Wix subscription and the signed WaiverForever document so an
     admin can inspect where the typo is, fix it, or link the waiver in 1 click), or
   - suggests the right **active Family-plan sponsor** using **fuzzy address matching**
     (highest confidence) with **last-name matching** as a lower-confidence fallback.
2. Posts actionable Discord cards with 1-click confirmation buttons (plus a zero-typing
   sponsor picker and a "Not a member" / "Dismiss" button) — without flooding the
   channel with guests, workshop attendees, or historical waivers.
3. Provides a manual slash-command fallback (`/doorman family link`) powered by
   **Discord's native dynamic autocomplete**, so nobody ever has to memorize IDs or type
   exact names/emails — covering both different-surname/unmatched-address waivers and
   existing lapsed/manual members.
4. Provisions the dependent + UniFi door user right away and triggers a sync pass (in
   sync mode) so their waiver PIN is synced immediately.

## Decisions

| Question | Decision |
| --- | --- |
| Eligible sponsors | **Active Family-plan Wix members only**, everywhere (auto-matching, button pickers, and `/doorman family link`). |
| Unmatched waivers with no address/last-name match | **Do not auto-post** to Discord (avoids noise from visitors/class attendees). Handle on-demand via `/doorman family link` (with live autocomplete) and `/doorman family pending`. |
| What happens on confirm in Discord | Provision the family dependent + UniFi door user immediately (`ProvisionDependent` with `WithUnifi: true`), link their waiver, and **automatically trigger a sync pass** (in sync mode) so their waiver PIN is set immediately. |
| Waiver looks like a name typo for an existing waiverless member | Skip family suggestions (don't create a duplicate dependent) and instead **post a Discord mismatch card** linking directly to both the **Wix subscription** and the **WaiverForever document** (plus a 1-click **Link waiver** button) so an admin can inspect where the typo is and reconcile it. |
| Minors listed on a waiver | **Out of scope** for this Discord flow; focus on adult signers. (Minors are already auto-covered once their parent is in the family, and Doorman never sets PINs for minors.) |
| Address privacy (carried from `docs/plans/waivers.md`) | **Never store, log, or post raw addresses.** Keep addresses in memory only for the duration of a sync pass; persist only `(waiver_id, sponsor_member_id, kind, score)` in `waiver_suggestions`. |

## To verify before building

- [ ] **Exact Wix family plan name(s)** in production (e.g. `"Family Membership"` vs
      annual/legacy variants). Default matching checks `strings.Contains(strings.ToLower(planName), "family")`
      when `FAMILY_PLAN_NAMES` is unset; verify that covers every real family tier and
      matches no non-family tier.
- [ ] **Active family sponsor count** in production: confirm whether it is typically
      ≤ 25 (so Discord's `StringSelectMenu` works directly without the modal search
      fallback, though we build the modal fallback for > 25 regardless).
- [ ] **WaiverForever `waiver.ID` length**: confirm typical ID length fits comfortably
      in Discord's 100-byte component `CustomID` limit (our IDs like `fam:ok:<waiverID>`
      leave ~90 bytes for `waiverID`).

## Design

### 1. Family-plan sponsor eligibility

Add a small helper (e.g., `reconcile.IsFamilyPlan(planName string, configured []string) bool`)
backed by an optional env var `FAMILY_PLAN_NAMES` (comma-separated, trimmed,
case-insensitive exact match). When `FAMILY_PLAN_NAMES` is empty (the default), any plan
name containing `"family"` (case-insensitive) qualifies.

An **eligible family sponsor** is a member row where:
1. `domain.CanSponsor(m) == nil` (`ManagedBy == ManagedByWix`).
2. Currently entitled on Wix (`st.WixEntitled == true` from cached `member_status`, or
   live `Resolve` during a pass / mutation).
3. `IsFamilyPlan(planName, configured)` is true (using `st.WixPlanName`, falling back to
   `m.PlanName` if no snapshot exists yet).

This rule is shared across:
- In-memory family suggestion matching (`internal/reconcile`)
- Discord sponsor pickers and autocomplete (`internal/discord`)
- Discord link validation before executing `ProvisionDependent` / `LinkExistingDependent`

`domain.CanSponsor` itself stays unchanged so existing web dashboard family records (if
any were ever linked under a non-family plan) keep working.

### 2. In-memory fuzzy address & last-name matching

#### Keeping addresses memory-only (`internal/reconcile/waiver.go`, `engine.go`, `snapshot.go`)

`pullWaivers` currently extracts `pins map[string]string` from the fresh pull and zeroes
it out right after `snapshot()`. Do the exact same thing for addresses:

- `pullWaivers` returns `addrs map[string]waiverforever.Address` (keyed by waiver ID;
  `nil` on a stale pass).
- Pass `addrs` into `waiverInput` for `snapshot()`, then set `waiverAddrs = nil` right
  after `snapshot()` returns.
- Never copy `Address` into `domain.Waiver`, SQLite, `slog`, `audit_log`, or Discord
  messages.

#### Address normalization & fuzzy matching (`internal/reconcile/address.go`, new)

Pure, zero-dependency Go helper for US postal addresses parsed from
`waiverforever.Address{Line1, Line2, City, State, Zip}`:

1. **Normalize into structured parts (`normAddress`)**:
   - Combine `Line1` and `Line2`, lowercase, strip punctuation (keeping `#` briefly for
     unit extraction, then dropping).
   - **Unit extraction**: extract trailing/line2 unit designators (`apt`, `apartment`,
     `unit`, `ste`, `suite`, `#`, `lot`, `bldg`, `fl`, `floor`) into `unit` (alphanumeric
     only, e.g. `"4b"`).
   - **House number**: extract leading street number token (`"123"`, `"123a"`) or PO Box
     number (`"po box 42"` → `poBox: "42"`).
   - **Street body**: canonicalize USPS directionals (`n`→`north`, `s`→`south`,
     `e`→`east`, `w`→`west`, `ne`→`northeast`, `nw`→`northwest`, `se`→`southeast`,
     `sw`→`southwest`) and common suffixes (`st`→`street`, `rd`→`road`, `dr`→`drive`,
     `ln`→`lane`, `ave`→`avenue`, `ct`→`court`, `blvd`→`boulevard`, `pl`→`place`,
     `cir`→`circle`, `trl`→`trail`, `pkwy`→`parkway`, `hwy`→`highway`, `ter`→`terrace`).
   - **Location**: `zip5` = first 5 digits of `Zip`; `state` = canonical 2-letter code
     (map full US state names like `"north carolina"` → `"nc"`); `city` = lowercased
     letters/spaces.
2. **Matching rules (`matchAddress(a, b normAddress) (score float64, ok bool)`)**:
   - **PO Box**: both PO boxes with exact same box number + matching `zip5` (or
     `city`+`state`) → `1.0`.
   - **Street address**:
     - Both must have a non-empty `houseNum` and `street`.
     - **Exact `houseNum` match required** (prevents neighbors like `123 Oak St` and
       `125 Oak St` from matching).
     - **Unit guard**: if both have a non-empty `unit`, they must match exactly (prevents
       `Apt 2A` from matching `Apt 4B` in the same building).
     - **Location guard**: require at least one location check to agree: if both have
       `zip5`, they must be equal; otherwise if both have `city` and `state`, `state`
       must match and `EditDistance(a.city, b.city) <= 1`. If neither has usable
       zip/city+state, return `ok = false`.
     - **Street similarity**:
       - Exact `a.street == b.street` (or one side omitted the street suffix and the
         street name without suffix matches identically, e.g. `"oak"` vs `"oak street"`):
         score `1.0` (or `0.90` if one side has a `unit` and the other omitted it).
       - Small typo tolerance: `EditDistance(a.street, b.street) <= maxDist` (`1` when
         shorter street is ≤ 6 runes, `2` when > 6 runes): score `0.85` (or `0.80` if
         one side omitted `unit`).
       - Otherwise `ok = false`.

#### Family suggestion computation (`internal/reconcile/waiver.go`)

Add two suggestion kinds to `internal/domain/types.go`:
- `WaiverSuggestFamilyAddress = "family_address"` (score `0.80`–`1.0`)
- `WaiverSuggestFamilyLastName = "family_lastname"` (score `0.50`)

During `snapshot()`, after `matchWaivers`:
1. Collect eligible active Family-plan sponsors (`sponsorID -> *domain.Member`).
2. Index each family's known addresses (when `!waivers.stale` and `waivers.addrs != nil`):
   for every sponsor and every existing member with `SponsorID == sponsor.ID`, if they
   have a matched valid waiver with an address in `waivers.addrs`, attach that normalized
   address to the sponsor.
3. For each unmatched **adult** signer (`u.MinorName == ""` and
   `u.Waiver.Age == domain.WaiverAgeAdult`):
   - **Typo / mismatch check**: if `waiverSuggestions` already produced a
     `WaiverSuggestName` suggestion for this waiver (meaning an existing member who
     *lacks* a waiver has a name within 2 edits, like Jon Smith / John Smith), **skip
     family suggestions** for this waiver so we don't suggest creating a duplicate
     dependent — and instead emit a **`name` Discord mismatch prompt** (see §3 & §4)
     linking directly to the subscriber in Wix and the waiver in WaiverForever so an
     admin can inspect where the typo/email mismatch is and resolve it.
   - **Tier 1 — Address match**: score against every eligible family sponsor's indexed
     addresses (taking the best score per sponsor). Emit `WaiverSuggestFamilyAddress` for
     every matching sponsor (highest score first, capped at `maxSuggestions`).
   - **Tier 2 — Last-name fallback**: only when Tier 1 found no address matches for this
     waiver (and `NormName(u.Waiver.LastName) != ""`). Match `NormName(u.Waiver.LastName)`
     against each eligible family sponsor's `NormName(sp.LastName)` (and any existing
     dependent's last name in that family, in case a spouse already joined under a second
     surname). Emit `WaiverSuggestFamilyLastName` for each matching sponsor.
   - **Stale pass preservation**: when `waivers.stale` is true (so `waivers.addrs` is
     nil), preserve the previous pass's `WaiverSuggestFamilyAddress` rows for still-unmatched
     waivers rather than wiping them out on a transient WaiverForever outage.

All suggestions are saved in the existing `waiver_suggestions` table — no schema change
needed for `waiver_suggestions`!

### 3. Prompt deduplication & dismissal state (`024_waiver_prompts.sql`)

Add a new SQLite table to track Discord prompt lifecycle and dismissals (covering both
family-link prompts and existing-member name-typo mismatch prompts) so Doorman never
spams the ops channel and never floods on first deploy:

```sql
-- Tracks Discord prompts and dismissals for unmatched waivers (both family-link
-- suggestions and existing-member name/email mismatch alerts).
-- Waivers already present when this migration runs are baselined so first deploy never
-- floods the ops channel with historical visitor/guest waivers.
CREATE TABLE waiver_prompts (
    waiver_id            TEXT PRIMARY KEY,
    status               TEXT NOT NULL, -- 'baselined' | 'notified' | 'dismissed' | 'linked'
    discord_channel_id   TEXT NOT NULL DEFAULT '',
    discord_message_id   TEXT NOT NULL DEFAULT '',
    suggested_member_id  TEXT NOT NULL DEFAULT '', -- sponsor id (family) or existing member id (name mismatch)
    match_kind           TEXT NOT NULL DEFAULT '', -- 'family_address' | 'family_lastname' | 'name' | ''
    acted_by             TEXT NOT NULL DEFAULT '',
    acted_at             TEXT NOT NULL DEFAULT '',
    created_at           TEXT NOT NULL
);

INSERT OR IGNORE INTO waiver_prompts (waiver_id, status, created_at)
SELECT id, 'baselined', COALESCE(NULLIF(signed_at, ''), datetime('now'))
FROM waivers;
```

Lifecycle semantics:
- **Baselined (`'baselined'`)**: Existing waivers present at migration time. Never
  auto-posted to Discord, **still visible** in `/doorman family link` autocomplete and
  `/doorman family pending` if still unmatched (so you can still link someone who signed
  right before deploying).
- **Zero-signal new waiver**: Not inserted into `waiver_prompts`. Nothing posted to
  Discord. If their sponsor later signs a waiver and an address match appears on a
  subsequent pass (or a waiverless member appears whose name matches), it triggers a
  prompt then! Meanwhile, they are immediately selectable via `/doorman family link` and
  `/doorman family pending`.
- **Auto-prompted (`'notified'`)**: When a pass computes `name` (existing-member typo),
  `family_address`, or `family_lastname` suggestions for a waiver with no row in
  `waiver_prompts`, the engine includes it in `PassReport.NewWaiverPrompts`. Before (or
  right as) the Discord notifier posts the card, the store records `'notified'` with
  `discord_channel_id`, `discord_message_id`, `suggested_member_id` (for a single top
  candidate), and `match_kind`.
  - Saving `suggested_member_id` alongside the message guarantees that clicking the
    1-click confirm button always acts on the exact person printed on the button label,
    even if a later pass changes suggestions.
- **Dismissed (`'dismissed'`)**: Operator clicked `[Not a member]` / `[Dismiss]`. Excluded
  from future auto-prompts and `/doorman family pending` (and hidden from family
  suggestions on `/links`). Still recoverable if someone explicitly searches in
  `/doorman family link`.
- **Linked (`'linked'`)**: Operator confirmed either a family link or a direct waiver
  link. Never prompted again.

Also promote `waiverURL` from `internal/web/deeplink.go` into `domain.WaiverURL(waiverID string) string`
(`https://app.waiverforever.com/get_signed_doc/<escaped-id>`), right beside
`domain.WixSubscriptionURL(siteID, subscriptionID)`, so both `internal/web` and
`internal/discord` share one source of truth for deep links.

Add corresponding methods on `store.Store` (implemented in `SQLite` and `Memory`):
- `ListWaiverPrompts(ctx) (map[string]domain.WaiverPrompt, error)`
- `UpsertWaiverPrompt(ctx, p domain.WaiverPrompt) error`

### 4. Discord bot UX & interaction plumbing (`internal/discord`)

#### Narrow write interface (preserving Doorman's structural boundary)

Today `Bot` takes a read-only `Reporter` and a narrow `*Sync`. Add a narrow `*Family`
dependency (nil in viewer mode) wired in `internal/cli/serve.go`:

```go
type Family struct {
    Store         FamilyStore       // read members/statuses/waivers/suggestions/prompts + LinkWaiver + UpsertFamilyPrompt
    Do            func(ctx context.Context, op reconcile.Op) (*domain.Member, error) // Runner.Do
    StartSync     func(apply bool) (<-chan reconcile.Outcome, bool)                 // Runner.Start
    ApplyEnabled  func() bool                                                       // Runner.Status().ApplyEnabled
    Audit         AuditLog
    FamilyPlans   []string                                                          // config.FamilyPlanNames
}
```

#### Expanding `Bot.onInteraction` (`internal/discord/discord.go`)

Currently `onInteraction` only accepts `discordgo.InteractionApplicationCommand`. Extend
it to handle all four interaction types — **all still gated by `b.allows(i.GuildID, i.ChannelID)`
and wrapped in the existing `recover()`**:

1. `InteractionApplicationCommand`: existing `/doorman status|check|sync` plus new
   `SubCommandGroup` `/doorman family <link|pending|list>`.
2. `InteractionApplicationCommandAutocomplete`: live autocomplete for
   `/doorman family link` (`person`, `sponsor`) and `/doorman family list` (`sponsor`).
   Reads SQLite directly and responds immediately with
   `InteractionResponseApplicationCommandAutocompleteResult` (≤ 25 choices, well under
   Discord's 3-second deadline).
3. `InteractionMessageComponent`: button clicks and select-menu picks on family prompt
   cards and `/doorman family pending`.
4. `InteractionModalSubmit`: sponsor search modal fallback when > 25 active family-plan
   sponsors exist.

No new Discord gateway intents (`IntentsNone` receives all four interaction types) and no
new channel permissions are required.

#### Proactive waiver prompt cards (posted by `Notifier`)

When `PassReport.NewWaiverPrompts` is non-empty, `Notifier` posts one compact embed with
components per new prompt (separate from the pass summary embed so each waiver card can
be clicked and updated independently). Every card includes a markdown link to the signed
waiver via `domain.WaiverURL(waiverID)` and, when a Wix member has a subscription ID, a
markdown link to Wix via `domain.WixSubscriptionURL(wixSiteID, subscriptionID)`.

- **Existing member name/email mismatch (`match_kind = "name"`):**
  - Color: warn/amber; Title: `Unmatched waiver — possible typo for existing member`
  - Description:
    `**Waiver:** [Jon Smith](https://app.waiverforever.com/get_signed_doc/...) (`jsmith1987@example.com` · signed Dec 30)`
    `**Existing member (no waiver):** [John Smith](https://manage.wix.com/dashboard/.../subscriptions/...) (`john.smith@example.com`)`
    `Emails didn't match, so Doorman skipped family suggestions. Check both links to fix any typo, or link this waiver directly:`
    *(If the existing member has no Wix subscription — e.g. a manual or UniFi role member — show their plain name, or link to `DASHBOARD_URL/members/<id>` if configured.)*
  - Components (1 `ActionsRow`):
    - Primary button (`wv:link:<waiverID>`): `Link waiver to John Smith` (when a single
      candidate matched; if multiple candidates matched, a `StringSelectMenu`
      `wv:pick:<waiverID>` listing them)
    - Secondary button (`fam:other:<waiverID>`): `Link as family member instead` (in case
      they really *are* a second person in the family with a very similar name!)
    - Secondary button (`fam:ignore:<waiverID>`): `Dismiss`
- **High confidence — single address match (`match_kind = "family_address"`):**
  - Color: accent/amber; Title: `Possible family member`
  - Description:
    `**[Alex Rivera](https://app.waiverforever.com/get_signed_doc/...)** (`alex@example.com` · signed Dec 30)`
    `Matches **[Sam Fox](https://manage.wix.com/dashboard/.../subscriptions/...)** (Family Membership) — **same address**`
  - Components (1 `ActionsRow`):
    - Primary/Success button (`fam:ok:<waiverID>`): `Add to Sam Fox's family`
    - Secondary button (`fam:other:<waiverID>`): `Pick another sponsor`
    - Danger/Secondary button (`fam:ignore:<waiverID>`): `Not a member`
- **Lower confidence — single last-name match (`match_kind = "family_lastname"`):**
  - Description:
    `**[Jordan Fox](https://app.waiverforever.com/get_signed_doc/...)** (`jordan@example.com` · signed Dec 30)`
    `Possible match: **[Sam Fox](https://manage.wix.com/dashboard/.../subscriptions/...)** (Family Membership) — *same last name (address didn't match)*`
  - Same 3 buttons (confirm button styled Secondary rather than Success to visually signal
    lower confidence).
- **Multiple family candidates** (e.g., two Family sponsors share a last name or address):
  - Description lists the candidates (each linked to Wix) and match reason(s).
  - Row 1: `StringSelectMenu` (`fam:pick:<waiverID>`) pre-populated with those candidate
    sponsors (`Sam Fox — Family Membership (same last name)`).
  - Row 2: `[Pick another sponsor]` (`fam:other:<waiverID>`) + `[Not a member]`
    (`fam:ignore:<waiverID>`).

Note: `postMessage` returns the created `*discordgo.Message` so `Notifier` records
`discord_channel_id` and `discord_message_id` into `waiver_prompts`.

#### Button / Select / Modal handlers

- **`wv:link:<waiverID>`** & **`wv:pick:<waiverID>`** (existing-member waiver link):
  1. Acknowledge with `InteractionResponseDeferredMessageUpdate`.
  2. Look up the waiver + target member (`suggested_member_id` for `wv:link`, selected
     value for `wv:pick`). Verify the waiver isn't already linked to another member.
  3. Record `Store.LinkWaiver(ctx, domain.WaiverLink{MemberID, WaiverID, LinkedBy: actor(user), LinkedAt: now})`,
     write audit entry (`waiver.link`, target `member.ID`, `Actor: actor(user)`), and mark
     `waiver_prompts` as `status = 'linked'`.
  4. Edit the original card in-place: green embed (`✅ Linked waiver to John Smith by
     @alice`) with buttons removed, and trigger a sync pass (full sync in sync mode,
     check in check mode) so their waiver status clears and their door PIN is applied
     immediately.
- **`fam:ok:<waiverID>`** (1-click confirm) & **`fam:pick:<waiverID>`** (candidate select):
  1. Acknowledge with `InteractionResponseDeferredMessageUpdate` (so we can edit the
     original card cleanly without a 3-second race).
  2. Look up the waiver + sponsor (`suggested_member_id` for `fam:ok`, selected value for
     `fam:pick`). Validate the waiver is still unmatched/not linked and the sponsor is
     still an active Family-plan Wix member. If already handled (e.g. via dashboard or
     another click), edit the card to reflect current state and return.
  3. Execute the shared `linkWaiverToFamily` flow (below).
  4. Edit the original card in-place: green embed (`✅ Linked Alex Rivera to Sam Fox's
     family by @alice`), clear components (buttons removed).
- **`fam:other:<waiverID>`** (Pick another sponsor):
  - Load all active Family-plan sponsors from SQLite.
  - **If 0 sponsors**: ephemeral reply `"No active Family-plan sponsors found."`
  - **If 1–25 sponsors**: ephemeral reply with a `StringSelectMenu`
    (`fam:sel:<waiverID>:<origMsgID>`) listing every active Family-plan sponsor (`Sam Fox
    — Family Membership`). Selecting one executes `linkWaiverToFamily`, edits the
    ephemeral message to confirmed, and edits the original channel card in-place (via
    `s.ChannelMessageEditComplex`) to green with buttons removed!
  - **If > 25 sponsors**: respond with `InteractionResponseModal`
    (`fam:modal:<waiverID>:<origMsgID>`) containing a single short text input
    `"Sponsor name"`. On submit, filter active Family-plan sponsors by case-insensitive
    substring match and reply ephemerally with a `StringSelectMenu` of up to 25 matches
    (or `"No matching Family-plan sponsors"`).
- **`fam:ignore:<waiverID>`** (Not a member / Dismiss):
  - Persist `status = 'dismissed'`, `acted_by = actor(user)`, `acted_at = now` in
    `waiver_prompts`.
  - Record audit entry (`waiver.prompt_dismiss`, target `waiverID`).
  - Edit the original card in-place: muted/grey embed (`Dismissed Alex Rivera by
    @alice`), clear components.

#### Slash commands under `/doorman family`

1. **`/doorman family link person:<autocomplete> sponsor:<autocomplete>`**
   - **`person` autocomplete**:
     - Queries unmatched adult waivers (not linked, not already matched to a member; puts
       non-dismissed first, dismissed at bottom with `(dismissed)` tag just in case an
       operator changes their mind) **plus** eligible existing members (`Manual` or
       lapsed `Wix` without a sponsor — same rule as `linkExistingCandidates`).
     - Filters by case-insensitive substring across name + email (empty query returns the
       most recent 25, newest waivers first).
     - Choice labels (≤ 100 chars):
       - Waiver: `Taylor Kim — waiver Dec 30 (taylor@example.com)` → value `w:<waiverID>`
       - Existing member: `Taylor Kim — lapsed Wix member (taylor@example.com)` → value
         `m:<memberID>`
   - **`sponsor` autocomplete**:
     - Queries active Family-plan Wix sponsors, filtered by case-insensitive substring on
       name/email, sorted by name, up to 25 results.
     - Choice label: `Sam Fox — Family Membership (1 dependent)` → value `<memberID>`
   - **Execution**:
     - If `person` starts with `w:`: run `linkWaiverToFamily` (same code path as the
       button!). If an earlier prompt card exists in `waiver_prompts` with a
       `discord_message_id`, also edit that original card in-place to remove its stale
       buttons.
     - If `person` starts with `m:`: validate sponsor is active Family-plan, run
       `Runner.Do(ctx, reconcile.LinkExistingDependent(sponsor.ID, memberID))`, record
       audit entry (`member.link_existing_dependent`, `Actor: discord:<user> (<id>)`),
       and trigger a sync pass (in sync mode) to reactivate door access immediately.
     - Reject raw un-autocompleted free text cleanly with a helpful ephemeral message:
       `"Pick a person and sponsor from the autocomplete suggestions."`
2. **`/doorman family pending`**
   - Lists up to 10 most recent unmatched adult waivers that haven't been dismissed
     (highlighting any address/last-name match), with a `StringSelectMenu` to pick one
     and link it via the same sponsor picker flow (or dismiss it). Gives operators a way
     to browse zero-signal waivers without leaving Discord.
3. **`/doorman family list [sponsor:<autocomplete>]`** (read-only)
   - Lists active Family-plan sponsors and their dependents (or one sponsor's family in
     detail when `sponsor` is supplied). Uses the existing read-only store surface so it
     works in viewer mode too.

#### Shared `linkWaiverToFamily` execution path

1. Guard viewer mode (`b.family == nil`) → reply explaining this process is read-only.
2. Load waiver from `LoadWaivers` and verify it exists and isn't already linked in
   `waiver_links` (and isn't already matched to a member via `member_status.waiver_id`).
3. Load sponsor and verify active Family-plan Wix eligibility (`CanSponsor`,
   `WixEntitled`, `IsFamilyPlan`).
4. Call `Runner.Do(ctx, reconcile.ProvisionDependent(reconcile.DependentOptions{SponsorID: sponsor.ID, First: w.FirstName, Last: w.LastName, PersonalEmail: w.Email, WithUnifi: true}))`.
   - On `reconcile.ErrBusy`: reply ephemerally `"A sync pass is running right now — try
     again in a moment."` and leave any card buttons intact.
5. Call `Store.LinkWaiver(ctx, domain.WaiverLink{MemberID: dep.ID, WaiverID: w.ID, LinkedBy: actor(user), LinkedAt: now})`
   so the waiver is immediately and deterministically bound to the new dependent even if
   the family shares an email address or the waiver had no email.
6. Record audit entry (`member.create_dependent`, target `dep.ID`, `Actor: actor(user)`).
7. Mark `waiver_prompts` as `status = 'linked'` (`acted_by`, `acted_at`).
8. **Trigger follow-up sync pass**:
   - If `b.family.ApplyEnabled()` (sync mode): call `done, started := b.family.StartSync(true)`.
     - If `started`: mention `"Running a full sync pass now to set their door PIN…"` and
       await `done` on a goroutine (reusing `awaitOutcome` pattern) to edit the reply
       with the final outcome (e.g., whether `set_pin` succeeded, was withheld because
       `WAIVER_PIN_SYNC` is off, or was rejected by UniFi).
     - If `!started`: note `"A sync pass is already running — their door PIN will be set
       on the next pass."`
   - If not in sync mode (check mode): start a read-only check pass `StartSync(false)` to
     refresh the dashboard snapshot, and note `"Check mode: UniFi door user created; run
     /doorman sync to apply their door PIN."`

### 5. Web dashboard parity (`internal/web`)

Keep `/links` consistent with the new suggestions and dismissals:
- Show `WaiverSuggestFamilyAddress` and `WaiverSuggestFamilyLastName` badges on the
  `/links` page's **Unmatched waivers** section (with a Confirm button calling the same
  `ProvisionDependent` + `LinkWaiver` path, and hiding `'dismissed'` prompts) — or leave
  web confirm buttons as a small follow-up PR while ensuring `/links` ignores the new
  `Kind` values cleanly in PR 1 (already safe because `internal/web/waivers.go` checks
  `if g.Kind == domain.WaiverSuggestName`).

### 6. Sandbox support (`internal/sandbox`, `internal/discord/offline.go`)

Per `CLAUDE.md`:
- Add `internal/sandbox/scenarios/family-linking.json` containing:
  - Active Family Membership sponsors with waiver addresses (e.g., `"12 Oak Street, Apt 2,
    Wilmington NC 28401"` and `"45 Pine Rd, Wilmington NC 28403"`).
  - An active Individual Membership member with a waiver address and shared last name
    (must **not** appear as a sponsor match or in pickers).
  - Unmatched adult waiver matching by fuzzy address (`"12 Oak St #2, Wilmington, North
    Carolina 28401-1234"`) → high-confidence card.
  - Unmatched adult waiver matching by fuzzy street typo (`"45 Pien Road, Wilmington NC
    28403"`) → high-confidence card.
  - Unmatched adult waiver at a neighbor's address (`"14 Oak Street, Wilmington NC
    28401"`) → must **not** match!
  - Unmatched adult waiver matching a Family sponsor by last name only (different
    address) → lower-confidence card.
  - Unmatched adult waiver with different last name and different address (for testing
    `/doorman family link` and `/doorman family pending`).
  - Unmatched adult waiver whose name is 1 edit from a waiverless existing member
    (triggers the **possible typo for existing member** Discord card with both Wix
    subscription + WaiverForever links and a 1-click **Link waiver** button, instead of a
    family prompt).
  - A lapsed individual Wix member (for testing `/doorman family link` on an existing
    member).
- Extend `OfflinePost` / `internal/discord/offline.go` so sandbox mode captures posted
  family prompt cards (including their button labels) in the `/sandbox` Discord outbox
  and lets you simulate clicking buttons or running `/doorman family` commands locally.

## Implementation order (shippable PRs)

1. **PR 1: Family-plan filter + in-memory fuzzy address & last-name matching**
   - `FAMILY_PLAN_NAMES` config + `Describe` + `IsFamilyPlan` helper.
   - `internal/reconcile/address.go` + comprehensive table tests (abbreviations, units,
     ZIP+4, state names, typos, neighbor/apartment rejection, PO boxes, and verifying no
     address text ever reaches SQLite or logs).
   - Return in-memory `addrs` from `pullWaivers`, compute `WaiverSuggestFamilyAddress`
     and `WaiverSuggestFamilyLastName` in `snapshot()`, preserve address suggestions on
     stale pulls, apply typo guard.
   - Verify `internal/web/waivers.go` cleanly ignores non-`name` kinds until PR 4.

2. **PR 2: Prompt tracking migration + proactive Discord cards (family & typo mismatch)**
   - Promote `waiverURL` to `domain.WaiverURL`.
   - Migration `024_waiver_prompts.sql` + `Store` methods (`SQLite` & `Memory`).
   - Emit `PassReport.NewWaiverPrompts` for newly matched waivers (`name`,
     `family_address`, `family_lastname`) not yet in `waiver_prompts`.
   - Extend `internal/discord/discord.go` to handle `InteractionMessageComponent` and
     `InteractionModalSubmit` (channel-locked, panic-recovered).
   - Post prompt cards from `Notifier` (with Wix subscription + WaiverForever deep links),
     wire `wv:link` / `wv:pick` (existing-member waiver link), `fam:ok`, `fam:pick`,
     `fam:other` (≤ 25 select menu + > 25 modal fallback), `fam:sel`, and `fam:ignore`.
   - Shared `linkWaiverToFamily` and direct-waiver-link flows: `ProvisionDependent` (for
     family) + `LinkWaiver` + audit log + in-place card update + auto-trigger sync pass in
     sync mode.

3. **PR 3: `/doorman family` slash commands with live autocomplete**
   - Register `family` `SubCommandGroup` (`link`, `pending`, `list`) under `/doorman`.
   - Add `InteractionApplicationCommandAutocomplete` handler in `discord.go` with fast
     SQLite search for `person` (unmatched waivers + eligible existing members) and
     `sponsor` (active Family-plan Wix sponsors).
   - Wire `LinkExistingDependent` for existing-member picks and `linkWaiverToFamily` for
     waiver picks (updating any earlier prompt card in-place).
   - Add `internal/sandbox/scenarios/family-linking.json` and offline bot simulation.

4. **PR 4 (optional polish): Web `/links` parity & README docs**
   - Surface `family_address` / `family_lastname` suggestions on `/links` alongside
     unmatched waivers (with screenshots via `cmd/screenshot`), and document
     `FAMILY_PLAN_NAMES` and `/doorman family` in `README.md`.

## Risks & mitigations

- **False-positive address matches between neighbors or apartment units**: Mitigated by
  strictly requiring exact house number and (when both present) exact unit number, plus
  matching ZIP5 or city+state, and always requiring human 1-click confirmation before
  provisioning.
- **Channel noise from non-member guests/class waivers**: Mitigated by only auto-posting
  when an address or last-name match exists against an active Family-plan sponsor,
  baselining existing waivers in migration `024`, and persisting dismissals.
- **Double-click race between two Discord operators**: Mitigated by checking
  `waiver_prompts.status` + `waiver_links` before provisioning, serializing through
  `Runner.Do`, and removing buttons in-place on the first click.
- **Double-provisioning a typo'd existing member**: Mitigated by routing `WaiverSuggestName`
  matches to a dedicated mismatch card (with Wix + WaiverForever links and a 1-click
  **Link waiver** button, plus a **Link as family member instead** escape hatch if they
  really are two different people with very similar names).
- **Sponsor hasn't signed a waiver yet**: Address matching won't fire, so last-name
  matching catches same-surname family members, and `/doorman family link` with
  autocomplete covers everyone else.

## Definition of done

- `go build ./... && go vet ./... && go test ./...` pass across all PRs.
- Unit tests cover address normalization/matching (including privacy check that nothing
  address-shaped reaches the store), prompt deduplication/baselining, Discord
  autocomplete filtering, button/select/modal handlers, and `ErrBusy`/viewer-mode guards.
- Sandbox scenario `internal/sandbox/scenarios/family-linking.json` exercises every
  branch end-to-end.
- `README.md` documents `FAMILY_PLAN_NAMES` and `/doorman family`.
