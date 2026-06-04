# Doorman

Doorman keeps **CF Makers** membership in sync across systems. [Wix](https://www.wix.com)
is the billing source of truth; Doorman reconciles who is *entitled* into
**Google Workspace** (account create/suspend) and **UniFi Access** (door user
create/deactivate + base policy), and emails each new member a one-time temp password.

It is a single, dependency-light Go binary that runs on-prem as a daemon.

## How it works

Every `POLL_INTERVAL` (default 10m) Doorman runs an idempotent reconcile pass:

1. Pull `ACTIVE` + `CANCELED` orders from Wix and compute the **entitled** set
   (a person is entitled if *any* of their orders is active, or canceled but still
   paid through the cycle). `PAUSED`/`ENDED` cut access immediately — no grace period.
2. **Provision / reactivate** everyone entitled: create a Google account (temp
   password, change-on-first-login, recovery email = personal email), create the
   UniFi door user + assign the base access policy, then email the welcome message.
3. **Deprovision** Wix-managed members no longer entitled by **suspending** (never
   deleting) both the Google and UniFi accounts. A future entitled cycle reactivates them.
4. Retry any welcome emails that failed to send.

A correlation row per person lives in a local SQLite store — the join table across
Wix, Google, and UniFi. Temp passwords are random, held only in memory, emailed once,
and **never persisted**.

**Manual members** (created via the CLI) are flagged `managed_by=manual` and are
structurally excluded from the deprovision diff — they are never auto-suspended.

See [reconciler-implementation.md](../reconciler-implementation.md) and `PLAN.md` for
the full design rationale.

## CLI

```
doorman run                                  # daemon: reconcile every POLL_INTERVAL
doorman reconcile-once [--dry-run]           # a single pass (cron-friendly / debugging)
doorman members add-manual --first F --last L --personal-email E [--no-google] [--no-unifi]
doorman members suspend <email>
doorman members reactivate <email>
doorman members resend-welcome <email>       # reset Google password + re-send welcome
doorman doctor                               # validate config + connectivity
```

`--dry-run` (or `DRY_RUN=true`) logs every intended mutation instead of performing it.

## Configuration

All config comes from the environment; required values are validated at startup.

| Env var | Req | Notes |
|---|---|---|
| `WIX_API_KEY` | ✅ | `Authorization` header value |
| `WIX_SITE_ID` | ✅ | `wix-site-id` header |
| `GOOGLE_SA_JSON_PATH` | ✅ | path to the mounted service-account key |
| `GOOGLE_IMPERSONATE` | ✅ | admin to impersonate (domain-wide delegation) |
| `WORKSPACE_DOMAIN` | ✅ | e.g. `cfmakers.com` |
| `UNIFI_BASE_URL` | ✅ | `https://<console-ip>:12445` |
| `UNIFI_BEARER_TOKEN` | ✅ | UniFi Access API token |
| `UNIFI_BASE_ACCESS_POLICY_ID` | ✅ | policy assigned on create |
| `UNIFI_TLS_INSECURE` | – | `true` for self-signed console cert (default false) |
| `STATE_DB_PATH` | – | default `/data/doorman.db` |
| `POLL_INTERVAL` | – | default `10m` |
| `DRY_RUN` | – | default `false` |
| `LOG_LEVEL` | – | `debug`/`info`/`warn`/`error` (default `info`) |

Secrets must never be logged. See [.env.example](.env.example).

## Develop

```sh
go build ./...     # build
go test ./...      # unit + client + reconcile tests
go vet ./...
go run ./cmd/doorman doctor   # needs real config
```

## Deploy

```sh
cd deploy
cp ../.env.example .env        # fill in secrets
mkdir -p secrets && cp /path/to/sa.json secrets/sa.json
docker compose up -d --build
```

The container is distroless, static, non-root, read-only root FS with a writable
`/data` volume. Runs on the LAN (reaches UniFi `:12445`; outbound to Wix + Google).

## Build sequence

Phased rollout (each phase runs via its own CLI verb before the daemon exists):

1. `reconcile-once --dry-run` prints the entitled set (no writes).
2. Google provisioning + welcome email, gated by `--dry-run` then live on a test account.
3. UniFi create/deactivate + base policy on a test door user.
4. Full `ReconcileOnce` + manual guard + welcome retry; `run` daemon; deploy.

## License

Doorman is licensed under the **GNU Affero General Public License v3.0 or later**
(AGPL-3.0-or-later). See [LICENSE](LICENSE) for the full text; each source file
carries an `SPDX-License-Identifier` header.

The AGPL's §13 network-use clause means that if you run a modified version of
Doorman and let others interact with it over a network, you must offer them the
corresponding source. All third-party dependencies are permissively licensed
(Apache-2.0, BSD-3-Clause, MIT, ISC, MPL-2.0) and compatible with this license;
they remain under their own terms.
