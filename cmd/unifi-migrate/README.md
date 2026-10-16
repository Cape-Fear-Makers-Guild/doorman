# unifi-migrate

Copies **active** door users from one UniFi Access controller to another, for the
move between buildings. UniFi Access can import users from CSV but can't export
them. The two controllers may also not be reachable at the same time (Tailscale
for one, UniFi's WireGuard for the other). So the copy is split in two, with a
CSV in between that you can review and edit.

## Workflow

```sh
# 1. On the network that reaches the OLD controller:
OLD_UNIFI_BASE_URL=https://<old-console>:12445 \
OLD_UNIFI_BEARER_TOKEN=... \
UNIFI_TLS_INSECURE=true \
go run ./cmd/unifi-migrate export -out users.csv

# 2. Fill in the pin column of users.csv for any member whose PIN you know.

# 3. Switch to the network that reaches the NEW controller, then dry-run:
NEW_UNIFI_BASE_URL=https://<new-console>:12445 \
NEW_UNIFI_BEARER_TOKEN=... \
NEW_UNIFI_BASE_ACCESS_POLICY_ID=<policy-id-on-the-new-controller> \
UNIFI_TLS_INSECURE=true \
go run ./cmd/unifi-migrate import -in users.csv

# 4. Review the plan, then write it:
go run ./cmd/unifi-migrate import -in users.csv -apply
```

`export` writes two files (mode 0600):

- **`users.csv`**: one row per ACTIVE user. Deactivated and pending users are left out.
  - Import reads `email, first_name, last_name, employee_number, onboard_time, pin`.
  - `old_had_pin`, `nfc_cards` and `touch_pass` are for reference only (they tell you whose PIN to fill in) and are ignored on import, as are any columns you add.
  - `export` won't overwrite an existing `users.csv`, because it may already hold PINs you typed in. Pass `-force` to overwrite it.
- **`nfc-reenroll.csv`**: one row per NFC card (name, email, display id, alias, card type), a worklist for re-tapping cards at a reader in the new building.

`import` validates the whole CSV before contacting the controller and reports every problem at once. It then checks that the base policy exists on the new controller, and matches each row to an existing user there: by email (case-insensitive), or by full name when the row has no email. For each row:

- **No match:** register the user (name, email, employee number, onboarding date), assign the base policy, and set the PIN if one is filled in.
- **Match:** assign the base policy if it's missing, and set the PIN only if the user has none. Existing PINs are never overwritten.
- **Several matches:** skip the row and report it, to be resolved by hand.

Without `-apply`, `import` only prints the plan. A failed row doesn't stop the others. The exit code is non-zero, and you can re-run `import`: completed work is detected and skipped, so a clean second run plans nothing.

## PINs

The API only ever returns a PIN's **hash**, so PINs can't be copied from the old controller. Only PINs you put in the `pin` column are set. Rows left blank get no PIN, and those members are enrolled by hand.

- PINs are 4–8 digits. **Spreadsheets strip leading zeros** (`0815` → `815`), so format the `pin` column as Text or edit the file in a text editor. `import` rejects a PIN shorter than 4 digits instead of guessing at the missing zeros.
- PINs are never printed; the plan shows only `PIN: set`.
- `users.csv` holds plaintext PINs once you've filled them in. **Delete it after the import.**

## Filling PINs from a membership sheet

If you keep PINs in a spreadsheet, `fill_pins.py` fills the `pin` column of `users.csv` from it
instead of typing them in. It needs [polars](https://pola.rs) (`uv run` installs it for you):

```sh
uv run cmd/unifi-migrate/fill_pins.py "Members - Current.csv" users.csv users-with-pins.csv
```

- Matches rows by email (case-insensitive) using the sheet's `Email` and `PIN` columns.
- Pads any PIN under 6 digits with leading zeros, since spreadsheets strip them. PINs of 6–8 digits are left as is.
- Keeps a `pin` already in `users.csv` and never overwrites it.
- Reports who still has no PIN, split into **no match** (no member with that email, so check for a changed email or name) and **matched but the sheet has no PIN**. PINs are never printed.
- Writes the output readable only by you. It holds plaintext PINs, so delete it after the import.

Then run `import -in users-with-pins.csv`.

## What doesn't carry over

| Credential | Why | What to do |
|---|---|---|
| PIN | API returns only a hash | `pin` column, or enroll by hand |
| NFC card | API returns only the old controller's hashed token, never the card's ID | Re-tap each card in `nfc-reenroll.csv` at the new building |
| Touch Pass | Licensed per console | Members re-activate the Access app |
| Face / fingerprint | Not exposed by the API | Re-enroll on site |

User groups and access policies aren't copied either: every imported user gets the one base policy.

Afterwards, `cmd/unifi-audit` pointed at the new controller lists users who still have no way to open a door.

## API tokens

Generate each token in that controller's UniFi Access settings UI at
`https://<BASE_URL>/access/settings/system`. It is shown only once, when created.

| Permission | Old controller (`export`) | New controller (`import`) |
|---|---|---|
| People & Groups | **View** | **Edit** |
| Access Policy | None | **View** |
| everything else (including Credentials) | None | None |

Setting a PIN is covered by People & Groups **Edit** (the API reference lists
`PUT /users/:id/pin_codes` under `edit:user`), so Credentials permission isn't needed.
It governs the separate `/credentials/*` endpoints (generating PINs, enrolling and
managing NFC cards), which this tool doesn't use. If a PIN assignment ever fails with a
permission error, add Credentials **Edit** to the new controller's token and re-run.

`NEW_UNIFI_BASE_ACCESS_POLICY_ID` is the new controller's policy id, not its name. Policy ids differ between controllers. See the top-level README for how to list them.
