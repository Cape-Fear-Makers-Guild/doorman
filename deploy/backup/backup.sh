#!/bin/sh
# Copyright (C) 2026 Cape Fear Makers Guild
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Takes rotating backups of doorman's SQLite database. Runs as the `backup`
# service in docker-compose.yml.
#
#   backup.sh          loop forever: back up every BACKUP_INTERVAL, keep the
#                      newest BACKUP_KEEP
#   backup.sh once     take one backup now (and prune), then exit
#   backup.sh restore doorman-<timestamp>.db.gz
#                      replace the database with that backup from BACKUP_DIR
#                      (stop doorman first); the database it replaces is kept
#                      beside it as doorman.db.pre-restore-<timestamp>
#
# Each backup is a consistent snapshot taken with sqlite3's .backup while
# doorman keeps running. It's checked with PRAGMA integrity_check, then written
# as $BACKUP_DIR/doorman-<UTC timestamp>.db.gz. Restore = gunzip it into the
# data volume while doorman is stopped (see README "Backups").
set -eu

DB=${BACKUP_DB:-/data/doorman.db}
DIR=${BACKUP_DIR:-/backups}
KEEP=${BACKUP_KEEP:-14}
INTERVAL=${BACKUP_INTERVAL:-24h}
# doorman's uid/gid in its distroless image. The backup runs as the same user so
# any -wal/-shm file sqlite3 creates stays writable by doorman.
RUN_AS=65532:65532
# Group that may read and manage the backups from the host (so you don't need
# sudo to ls/cp them); the host user's primary gid, usually 1000.
GID=${BACKUP_GID:-1000}

log() { echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) backup: $*"; }

# Started as root: make the backup dir ours, then drop to doorman's user.
if [ "$(id -u)" = 0 ]; then
	mkdir -p "$DIR"
	# setgid so new backups inherit the group; nobody outside it gets access.
	chown "65532:$GID" "$DIR"
	chmod 2770 "$DIR"
	# Backups copied in from another host (see README "Moving to a new host")
	# arrive owned by whoever copied them; make them ours.
	find "$DIR" -maxdepth 1 -name 'doorman-*.db.gz' -exec chown "65532:$GID" {} + -exec chmod 660 {} +
	# On a fresh host this container may mount the data volume before doorman
	# ever has, leaving it root-owned; doorman needs to write there.
	chown "$RUN_AS" "$(dirname "$DB")"
	exec su-exec "$RUN_AS" "$0" "$@"
fi

umask 007

to_seconds() {
	n=${1%[smhd]}
	case "$n" in '' | *[!0-9]*) return 1 ;; esac
	case "${1#"$n"}" in
	d) echo $((n * 86400)) ;;
	h) echo $((n * 3600)) ;;
	m) echo $((n * 60)) ;;
	*) echo "$n" ;;
	esac
}

newest() {
	ls -1 "$DIR"/doorman-*.db.gz 2>/dev/null | sort | tail -n 1
}

prune() {
	ls -1 "$DIR"/doorman-*.db.gz 2>/dev/null | sort -r | tail -n +$((KEEP + 1)) |
		while read -r old; do
			rm -f "$old"
			log "pruned $(basename "$old")"
		done
}

backup_once() {
	if [ ! -f "$DB" ]; then
		log "no database at $DB yet; skipping"
		return 1
	fi
	ts=$(date -u +%Y%m%dT%H%M%SZ)
	tmp="$DIR/.doorman-$ts.db"
	out="$DIR/doorman-$ts.db.gz"
	rm -f "$tmp" "$tmp.gz"

	# -readonly: never create or modify the live database.
	if ! sqlite3 -readonly "$DB" ".timeout 10000" ".backup '$tmp'"; then
		log "sqlite3 .backup failed"
		rm -f "$tmp"
		return 1
	fi
	# The copy inherits WAL mode; switch it to rollback mode so it is one
	# self-contained file (doorman turns WAL back on when it opens a restore).
	check=$(sqlite3 "$tmp" "PRAGMA journal_mode=DELETE" "PRAGMA integrity_check" 2>&1 || true)
	rm -f "$tmp-wal" "$tmp-shm"
	if [ "$check" != "delete
ok" ]; then
		log "integrity_check failed on new backup: $check"
		rm -f "$tmp"
		return 1
	fi
	gzip -9 "$tmp"
	mv "$tmp.gz" "$out"
	log "wrote $(basename "$out") ($(wc -c <"$out") bytes)"
	prune
}

case "$KEEP" in '' | *[!0-9]* | 0)
	log "BACKUP_KEEP must be a positive integer, got '$KEEP'"
	exit 1
	;;
esac
if ! secs=$(to_seconds "$INTERVAL") || [ "$secs" -le 0 ]; then
	log "BACKUP_INTERVAL must look like 30m, 6h, 1d, or plain seconds; got '$INTERVAL'"
	exit 1
fi

restore() {
	src="$DIR/$(basename "$1")"
	if [ ! -f "$src" ]; then
		log "no backup $src (put the file in deploy/backups/ and pass its name)"
		return 1
	fi
	# doorman serve in check/sync mode holds this flock while it runs, and
	# containers on one host share the kernel, so this sees it.
	if ! flock -n "$DB.lock" true 2>/dev/null; then
		log "doorman is running against $DB; stop it first (docker compose stop doorman)"
		return 1
	fi
	tmp="$DB.restore"
	rm -f "$tmp"
	if ! gunzip -c "$src" >"$tmp"; then
		log "could not decompress $src"
		rm -f "$tmp"
		return 1
	fi
	check=$(sqlite3 "$tmp" "PRAGMA integrity_check" 2>&1 || true)
	rm -f "$tmp-wal" "$tmp-shm" "$tmp-journal"
	if [ "$check" != ok ]; then
		log "integrity_check failed on $src: $check"
		rm -f "$tmp"
		return 1
	fi
	if [ -f "$DB" ]; then
		# Fold any WAL into the old file so the kept copy is complete.
		sqlite3 "$DB" "PRAGMA wal_checkpoint(TRUNCATE)" >/dev/null
		kept="$DB.pre-restore-$(date -u +%Y%m%dT%H%M%SZ)"
		mv "$DB" "$kept"
		log "kept the replaced database as $kept"
	fi
	rm -f "$DB-wal" "$DB-shm"
	mv "$tmp" "$DB"
	log "restored $(basename "$src") to $DB; start doorman again"
}

if [ "${1:-}" = restore ]; then
	if [ -z "${2:-}" ]; then
		log "usage: restore doorman-<timestamp>.db.gz"
		exit 1
	fi
	restore "$2"
	exit
fi

if [ "${1:-}" = once ]; then
	backup_once
	exit
fi

log "every $INTERVAL, keeping $KEEP, from $DB into $DIR"
while :; do
	# Time the next backup off the newest existing one, so restarting the
	# container doesn't take an extra backup (and rotate out an old one).
	if last=$(newest) && [ -n "$last" ]; then
		age=$(($(date +%s) - $(stat -c %Y "$last")))
		if [ "$age" -lt "$secs" ]; then
			sleep $((secs - age))
			continue
		fi
	fi
	backup_once || {
		log "retrying in 5m"
		sleep 300
	}
done
