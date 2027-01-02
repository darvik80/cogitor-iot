#!/bin/sh
set -e

if [ "$(id -u)" = "0" ]; then
  # Bind mounts are usually root-owned on the host: hand them to the runtime user.
  mkdir -p /var/lib/cogitor-iot /etc/cogitor-iot /var/log/cogitor-iot
  chown -R cogitor-iot:cogitor-iot /var/lib/cogitor-iot /etc/cogitor-iot /var/log/cogitor-iot 2>/dev/null || true
  exec su-exec cogitor-iot "$@"
fi

# Started with --user: the caller is responsible for volume permissions.
exec "$@"
