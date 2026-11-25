#!/bin/sh
# Stops the dashboard. start.sh then restarts the Kindle UI.
PIDFILE=/tmp/satellite.pid
[ -f "$PIDFILE" ] && kill "$(cat "$PIDFILE")" 2>/dev/null
exit 0
