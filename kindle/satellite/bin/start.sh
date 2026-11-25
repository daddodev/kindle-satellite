#!/bin/sh
# Pauses Kindle UI drawing, runs the dashboard and restores the UI when the
# dashboard exits, whether it quits, crashes or gets stopped with stop.sh.
# Exit the dashboard by holding a finger in the top right corner for 3 s.

DIR=$(cd "$(dirname "$0")/.." && pwd)
PIDFILE=/tmp/satellite.pid
LOG="$DIR/satellite.log"

if [ "$1" != "--supervise" ]; then
	if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
		exit 0
	fi
	# The scriptlet launcher runs inside the UI we are about to stop. A new
	# session keeps the supervisor alive when the UI's processes are killed.
	if command -v setsid >/dev/null 2>&1; then
		setsid "$0" --supervise "$@" </dev/null >/dev/null 2>&1 &
	else
		"$0" --supervise "$@" </dev/null >/dev/null 2>&1 &
	fi
	exit 0
fi
shift

# Keep one previous log; the Kindle's user storage is small.
[ -f "$LOG" ] && mv "$LOG" "$LOG.1"

exec >>"$LOG" 2>&1
wm_paused=
pillow_disabled=
statusbar_stopped=
child=
restore_ui() {
	[ -z "$wm_paused" ] || killall -CONT awesome
	[ -z "$pillow_disabled" ] || lipc-set-prop com.lab126.pillow disableEnablePillow enable
	[ -z "$statusbar_stopped" ] || start statusbar
	lipc-set-prop com.lab126.powerd preventScreenSaver 0
	lipc-set-prop com.lab126.appmgrd start app://com.lab126.booklet.home
	rm -f "$PIDFILE"
}
trap restore_ui EXIT
trap '[ -z "$child" ] || kill "$child" 2>/dev/null; exit 1' HUP INT TERM

# Let the scriptlet launcher finish drawing before pausing the window manager.
# Stopping lab126_gui can crash KPPMainAppV2 during its shutdown on the PW4.
sleep 2
echo "$(date) preparing Kindle display"
lipc-set-prop com.lab126.powerd preventScreenSaver 1
if lipc-set-prop com.lab126.pillow disableEnablePillow disable; then
	pillow_disabled=1
fi
if initctl status statusbar 2>/dev/null | grep -q 'start/running' && stop statusbar; then
	statusbar_stopped=1
fi
killall -STOP awesome || exit 1
wm_paused=1

"$DIR/bin/satellite" -config "$DIR/config.yaml" "$@" &
child=$!
echo "$child" >"$PIDFILE"
wait "$child"
echo "$(date) satellite exited with $?"
