#!/bin/sh
set -e

LIB=/opt/cogitor-iot/lib
ETC=/opt/cogitor-iot/etc

if [ "$(id -u)" = "0" ]; then
  # Bind mounts are usually root-owned on the host: hand them to the runtime user.
  mkdir -p "$LIB" "$ETC"
  chown -R cogitor-iot:cogitor-iot "$LIB" "$ETC" 2>/dev/null || true
  exec su-exec cogitor-iot "$@"
fi

# Started with --user: the caller is responsible for volume permissions.
exec "$@"
