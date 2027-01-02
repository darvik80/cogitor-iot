#!/bin/sh
set -e

STATE=/var/opt/cogitor-iot

if [ "$(id -u)" = "0" ]; then
  # Bind mounts are usually root-owned on the host: hand them to the runtime user.
  mkdir -p "$STATE/lib" "$STATE/etc" "$STATE/log"
  chown -R cogitor-iot:cogitor-iot "$STATE/lib" "$STATE/etc" 2>/dev/null || true
  chown root:cogitor-iot "$STATE/log"
  chmod 2750 "$STATE/log"
  exec su-exec cogitor-iot "$@"
fi

# Started with --user: the caller is responsible for volume permissions.
exec "$@"
