# unifi-check

One-shot E2E smoke test for the UniFi Access integration. All calls go to the real
UniFi API — no mocks. Exits non-zero on any API error.

## Usage

```sh
# Read-only (default): lists every door user with status, PIN state, and policies.
UNIFI_BASE_URL=https://<console-ip>:12445 \
UNIFI_BEARER_TOKEN=... \
UNIFI_TLS_INSECURE=true \
go run ./cmd/unifi-check

# Write round-trip: also creates a disposable test user, assigns the base access
# policy, deactivates, and reactivates it — verifying each step by reading the
# user back.
UNIFI_BASE_ACCESS_POLICY_ID=<policy-id> go run ./cmd/unifi-check -roundtrip
```

If `UNIFI_BASE_ACCESS_POLICY_ID` is set in read-only mode, users holding that policy
are marked `✓base` and a coverage count is printed. It must be the policy's opaque
id, not its display name (see the top-level README for how to list policy ids).

The developer API has no delete, so the `-roundtrip` test user is left
`DEACTIVATED`; remove it in the UniFi console afterwards.

## API token

Generate the token in the UniFi Access settings UI at
`https://<BASE_URL>/access/settings/system` — it is shown once at creation.

Required token permissions per mode:

| Permission | Read-only (default) | `-roundtrip` |
|---|---|---|
| People & Groups | **View** | **Edit** |
| Access Policy | **View** | **View** |
| everything else | None | None |

Access Policy View is needed because users are fetched with
`expand[]=access_policy` to resolve policy names, and the round-trip assigns the
base policy to the test user (assignment mutates the user, not the policy).
