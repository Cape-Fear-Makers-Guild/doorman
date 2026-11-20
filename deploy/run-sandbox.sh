#!/bin/sh
# Serve a sandbox-mode doorman (issue #145): fake Wix, Google, UniFi, and
# Discord, built from a scenario, on a fresh temp database. Nothing touches
# production. See the README's "Sandbox mode".
#
#   ./run-sandbox.sh                       # default scenario
#   ./run-sandbox.sh first-deploy          # a built-in scenario by name
#   ./run-sandbox.sh path/to/world.json    # a scenario file
#   ./run-sandbox.sh default --mode sync   # extra args go to `doorman serve`
#
# Serves http://localhost:${SANDBOX_PORT:-8090}, login admin / devpass.
# For a copy of the latest production backup, use sandbox-from-backup.sh.
set -eu

scenario=${1:-default}
[ $# -gt 0 ] && shift

# A scenario path is relative to where you ran this, not to the repo root.
case "$scenario" in
*/* | *.json) scenario=$(cd "$(dirname "$scenario")" && pwd)/$(basename "$scenario") ;;
esac

cd "$(dirname "$0")/.."
echo "sandbox: scenario $scenario on http://localhost:${SANDBOX_PORT:-8090} (admin / devpass)" >&2
WEB_ADDR=":${SANDBOX_PORT:-8090}" WEB_PASSWORD=devpass \
	exec go run -tags sandbox ./cmd/doorman serve --sandbox --scenario "$scenario" "$@"
