# CLAUDE.md

Guidance for Claude Code when working in this repository.

Doorman keeps CF Makers membership in sync across Wix (billing source of truth),
Google Workspace, and UniFi Access. It's a single dependency-light Go binary; see
[README.md](README.md) for architecture, the CLI, and configuration.

## CLI scope: no member-mutating subcommands

The CLI's only real job is running `doorman serve` — it has no subcommands
that mutate a member or account. When a task needs a new
way to mutate a member/account, add it to the web dashboard (the member detail
page's write actions, or the Links page's confirm flow — see `internal/web`)
instead of a new CLI subcommand.

## "Sync" in the UI, "reconcile" in the code

Anything a person reads (dashboard text, Discord replies, CLI help, README
prose) says **sync pass** / **full sync**. Code identifiers, the `reconcile`
package, the `reconcile_runs` table, `RECONCILE_*` env vars, routes, and the
`plan.reconcile` audit action keep "reconcile". They name the same thing, so
don't rename the internals to match.

## Issue priority is an org-level issue field, not a label

Priority on GitHub issues is the Cape-Fear-Makers-Guild org's **Priority** issue
field (Urgent / High / Medium / Low). It is not a label (don't create or apply
`priority: *` labels) and not a Project field. `gh issue create/edit` can't set
it yet, so use GraphQL with the `issue_fields` feature header:

```sh
# field + option ids
gh api graphql -H "GraphQL-Features: issue_fields" -f query='{organization(login:"Cape-Fear-Makers-Guild"){issueFields(first:20){nodes{... on IssueFieldSingleSelect{id name options{id name}}}}}}'
# set it (issueId is the issue's node id: gh issue view N --json id)
gh api graphql -H "GraphQL-Features: issue_fields" -f query='mutation{setIssueFieldValue(input:{issueId:"<ISSUE_ID>",issueFields:[{fieldId:"<FIELD_ID>",singleSelectOptionId:"<OPTION_ID>"}]}){clientMutationId}}'
```

## Sandbox scenarios for new features

Sandbox mode (`deploy/run-sandbox.sh [scenario]`; see the
README's "Sandbox mode") runs doorman against fake Wix/Google/UniFi/Discord.
When a change adds or alters a feature or guardrail, write a scenario that sets
it up, so either of us can try it in a browser. Add it to
`internal/sandbox/scenarios/<name>.json` when it's worth keeping (the
sandbox tests load every built-in scenario), or hand over a one-off file to
pass with `--scenario path/to/file.json`. Describe the world person by person
(`people`), use relative dates (`ends_in_days`), and say in `description`
what to try. Never put real member data in a scenario; the `mirror` scenario
is the way to work from a real backup.

## Sharing screenshots of UI changes

**Screenshots of any UI change are highly encouraged — share them directly in the
chat.** The web dashboard lives in `internal/web` (templ + htmx). Whenever you
touch a page, layout, or style there, capture the affected page(s) and attach the
PNG(s) so the change can be reviewed visually, not just described.

Capture with the existing tooling (no Wix/Google/UniFi credentials needed):

```sh
go run ./cmd/seed-testdb -force -db-path /tmp/shot.db          # synthetic data
WEB_ADDR=:8080 WEB_PASSWORD=devpass STATE_DB_PATH=/tmp/shot.db \
  go run ./cmd/doorman serve &                                 # serve read-only
go run ./cmd/screenshot -addr http://localhost:8080 \
  -user admin -pass devpass -out /tmp/shots                    # writes one PNG per page
```

`cmd/screenshot` captures every dashboard page (overview, members, problems, plan,
and a discovered member/plan detail page). For pages whose write actions or
trigger buttons viewer mode hides, serve a sandbox instead (see above) and
pass `-prefix sandbox-`; it also captures the /sandbox page. If a page needs richer data to be
meaningful, extend the fixture in `cmd/seed-testdb` rather than hand-editing the
database. CI runs this same flow on PRs and posts the results
(`.github/workflows/screenshots.yml`).
