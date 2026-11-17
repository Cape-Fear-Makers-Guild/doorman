#!/bin/sh
# Copyright (C) 2026 Cape Fear Makers Guild
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Opens sqlite3 on the live doorman database, read-only by default, while
# doorman keeps running. Runs in the backup service's image (which has sqlite3)
# with the data volume mounted, so it needs no sqlite3 on the host.
#
#   ./sqlite-shell.sh                                    interactive shell
#   ./sqlite-shell.sh "SELECT status, count(*) FROM members GROUP BY 1"
#   ./sqlite-shell.sh -header -column "SELECT ..."       any sqlite3 options
#   echo "SELECT 1" | ./sqlite-shell.sh                  SQL on stdin
#   ./sqlite-shell.sh --write                            allow writes (careful:
#                                                        doorman is live)
set -eu
cd "$(dirname "$0")"

mode=-readonly
if [ "${1:-}" = --write ]; then
	mode=
	shift
fi

# No TTY when SQL arrives on a pipe, so piped input and captured output work.
tty=
[ -t 0 ] || tty=-T

# shellcheck disable=SC2086 # $mode and $tty are deliberately empty or one word
exec docker compose run --rm --no-deps $tty \
	--user 65532:65532 --entrypoint sqlite3 \
	backup $mode -cmd ".timeout 5000" /data/doorman.db "$@"
