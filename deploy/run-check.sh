#!/bin/sh
set -e
cd "$(dirname "$0")"
LOG_LEVEL=debug RECONCILE_MODE=check docker compose up --build --force-recreate --attach doorman
