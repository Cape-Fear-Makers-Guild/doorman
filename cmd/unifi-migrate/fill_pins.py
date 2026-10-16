# /// script
# requires-python = ">=3.10"
# dependencies = ["polars"]
# ///
"""Fill the pin column of unifi-migrate's users.csv from a membership export.

Matches users.csv rows to the export by email (case-insensitive) and copies the
export's PIN into users.csv's pin column. PINs shorter than 6 digits are
left-padded with zeros, since spreadsheets strip leading zeros. A pin already in
users.csv is kept, not overwritten.

Reads every column as text so leading zeros survive. PINs are never printed;
the report names only members, never their PINs.

Usage:
    uv run cmd/unifi-migrate/fill_pins.py "Members - Current.csv" users.csv users-with-pins.csv
    (or: pip install polars && python cmd/unifi-migrate/fill_pins.py ...)
"""

import os
import re
import sys

import polars as pl

PIN_WIDTH = 6


def clean_pin(raw: str | None) -> str | None:
    """Normalize one PIN cell; None if blank. Raises ValueError if unusable."""
    if raw is None:
        return None
    pin = raw.strip()
    if not pin:
        return None
    # A spreadsheet number column can export 1234 as "1234.0".
    pin = re.sub(r"\.0+$", "", pin)
    if not pin.isdigit():
        raise ValueError("not all digits")
    if len(pin) > 8:
        raise ValueError("more than 8 digits")
    return pin.zfill(PIN_WIDTH)


def main(members_path: str, users_path: str, out_path: str) -> int:
    # infer_schema=False reads everything as strings: no stripped zeros, no
    # surprise number parsing of onboard_time or employee_number.
    members = pl.read_csv(members_path, infer_schema=False)
    users = pl.read_csv(users_path, infer_schema=False)

    for name, df, cols in (
        (members_path, members, ("Email", "PIN")),
        (users_path, users, ("email", "first_name", "last_name", "pin")),
    ):
        missing = [c for c in cols if c not in df.columns]
        if missing:
            print(f"error: {name} is missing column(s) {missing}", file=sys.stderr)
            return 1

    # One PIN per email from the membership export. Also remember every email the
    # export contains and why it may lack a usable PIN, so the report can tell
    # "no such member" apart from "member found, but no PIN".
    lookup: dict[str, str] = {}
    in_export: set[str] = set()
    unusable: set[str] = set()  # PIN present but not digits / too long
    for email, raw in members.select("Email", "PIN").iter_rows():
        key = (email or "").strip().lower()
        if not key:
            continue
        in_export.add(key)
        try:
            pin = clean_pin(raw)
        except ValueError:
            unusable.add(key)
            continue
        if pin is None:
            continue
        if key in lookup and lookup[key] != pin:
            unusable.add(key)  # conflicting PINs for one email: don't guess
        lookup[key] = pin
    for key in unusable:
        lookup.pop(key, None)

    keys = users["email"].fill_null("").str.strip_chars().str.to_lowercase()
    found = keys.map_elements(lambda k: lookup.get(k), return_dtype=pl.String)
    existing = users["pin"].fill_null("").str.strip_chars()
    existing = pl.select(pl.when(existing == "").then(None).otherwise(existing)).to_series()

    # Keep a pin already typed into users.csv; otherwise use the export's.
    filled = existing.fill_null(found)
    out = users.with_columns(filled.alias("pin"))
    out.write_csv(out_path)
    os.chmod(out_path, 0o600)  # now holds plaintext PINs

    # --- report: names only, never PINs ---
    def who(i: int) -> str:
        r = users.row(i, named=True)
        return f"{r['first_name']} {r['last_name']} <{r['email'] or 'no email'}>"

    n = users.height
    old_had = users["old_had_pin"] if "old_had_pin" in users.columns else None

    def tag(i: int) -> str:
        return "  [had a PIN on the old controller]" if old_had is not None and old_had[i] == "yes" else ""

    kept = [i for i in range(n) if existing[i] is not None]
    filled_now = [i for i in range(n) if existing[i] is None and found[i] is not None]
    no_pin = [i for i in range(n) if filled[i] is None]

    # Why each remaining user has no PIN.
    no_match, blank, bad = [], [], []
    for i in no_pin:
        k = keys[i]
        if not k or k not in in_export:
            no_match.append(i)
        elif k in unusable:
            bad.append(i)
        else:
            blank.append(i)

    def section(title: str, idxs: list[int]) -> None:
        if not idxs:
            return
        print(f"\n  {title} ({len(idxs)}):")
        for i in idxs:
            print(f"      {who(i)}{tag(i)}" + ("  (no email)" if not keys[i] else ""))

    print(f"{n} users in {users_path}")
    print(f"  {len(filled_now)} PIN(s) filled from {members_path}")
    if kept:
        print(f"  {len(kept)} already had a pin in {users_path} (kept)")
    print(f"  {len(no_pin)} still have no PIN -> enroll by hand")
    section("NO MATCH: no member with this email in the export", no_match)
    section("MATCHED, but the export has no PIN for them", blank)
    section("MATCHED, but the PIN is unusable (not digits / over 8 digits / conflicting rows)", bad)
    print(f"wrote {out_path} (mode 0600, contains PINs - delete after the import)")
    return 0


if __name__ == "__main__":
    if len(sys.argv) != 4:
        print(__doc__, file=sys.stderr)
        sys.exit(2)
    sys.exit(main(*sys.argv[1:]))
