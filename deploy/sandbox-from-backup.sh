#!/bin/sh
# Serve a sandbox-mode doorman (issue #145) against a copy of the newest
# backup in deploy/backups/: fake Wix, Google, UniFi, and Discord, built to
# match the copy (--scenario mirror). Nothing touches production, and the
# copy, which holds real member data, is deleted when this exits.
#
# Pass production's switches through the environment so the first pass plans
# what production would, e.g.:
#   WELCOME_EMAIL=off ./sandbox-from-backup.sh
set -eu
cd "$(dirname "$0")"

backup=$(ls backups/doorman-*.db.gz 2>/dev/null | sort | tail -n 1)
if [ -z "$backup" ]; then
	echo "no backups in deploy/backups/" >&2
	exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
gunzip -c "$backup" > "$tmp/doorman.db"
echo "sandbox: serving a copy of $backup on http://localhost:${SANDBOX_PORT:-8090} (admin / devpass)" >&2

cd ..
STATE_DB_PATH="$tmp/doorman.db" WEB_ADDR=":${SANDBOX_PORT:-8090}" WEB_PASSWORD=devpass \
	go run -tags sandbox ./cmd/doorman serve --sandbox --scenario mirror "$@"
