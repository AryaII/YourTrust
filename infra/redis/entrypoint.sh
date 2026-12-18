#!/bin/sh
# Redis with an ACL file so that `make ns-create` can add one ACL user per namespace (docs/conventions.md §13)
# and persist it with ACL SAVE. The default user gets REDIS_PASSWORD. Changing REDIS_PASSWORD later needs
# `make infra-reset` (the ACL file in the volume keeps the first password).
set -eu
: "${REDIS_PASSWORD:?REDIS_PASSWORD is required}"
if [ ! -f /data/users.acl ]; then
  umask 077
  printf 'user default on >%s ~* &* +@all\n' "$REDIS_PASSWORD" > /data/users.acl
fi
exec docker-entrypoint.sh redis-server --appendonly yes --aclfile /data/users.acl
