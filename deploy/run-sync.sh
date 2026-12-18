#!/bin/sh
# Start doorman in sync mode. Pass -d / --detach to run in the background;
# any extra arguments are forwarded to `docker compose up`.
set -eu
cd "$(dirname "$0")"

detach=false
for arg in "$@"; do
	case "$arg" in
	--) break ;;
	-d | --detach | --detach=true | --wait | --wait=true) detach=true ;;
	esac
done

if [ "$detach" = true ]; then
	RECONCILE_MODE=sync exec docker compose up --build --force-recreate "$@"
fi

RECONCILE_MODE=sync exec docker compose up --build --force-recreate --attach doorman "$@"
