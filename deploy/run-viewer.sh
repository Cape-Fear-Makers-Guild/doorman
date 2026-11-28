#!/bin/sh
set -e
cd "$(dirname "$0")"
RECONCILE_MODE=viewer docker compose up --build --force-recreate --attach doorman
