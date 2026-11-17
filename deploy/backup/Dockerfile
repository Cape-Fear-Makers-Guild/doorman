# Copyright (C) 2026 Cape Fear Makers Guild
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# The `backup` service in docker-compose.yml (see backup.sh), which also gives
# deploy/sqlite-shell.sh its sqlite3.
FROM alpine:3.22
RUN apk add --no-cache sqlite su-exec
COPY backup.sh /usr/local/bin/backup.sh
ENTRYPOINT ["/usr/local/bin/backup.sh"]
