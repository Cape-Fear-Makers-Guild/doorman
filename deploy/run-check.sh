#!/bin/sh
set -e
cd "$(dirname "$0")"
RECONCILE_MODE=check docker compose up --build --force-recreate
