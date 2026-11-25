#!/bin/sh
# Name: Satellite Wi-Fi SSH
# Author: kindle-satellite

set -eu
usbnet=/mnt/us/usbnet
key=/mnt/us/satellite/ssh-client.pub
config="$usbnet/etc/config"
pidfile="$usbnet/run/sshd.pid"

if [ ! -x "$usbnet/bin/usbnetwork" ] || [ ! -f "$config" ]; then
	echo "Install the queued USBNetwork package with ;log mrpi first."
	exit 1
fi
if [ ! -s "$key" ]; then
	echo "Missing Satellite SSH public key."
	exit 1
fi
address=$(ip -4 addr show wlan0 | awk '/inet / {split($2, addr, "/"); print addr[1]; exit}')
if [ -z "$address" ]; then
	echo "Connect the Kindle to Wi-Fi first."
	exit 1
fi
if [ -s "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then
	echo "Wi-Fi SSH is already running."
else
	umask 077
	hostkey=/var/local/satellite-ssh/host_ed25519
	mkdir -p "$(dirname "$hostkey")"
	if [ ! -s "$hostkey" ]; then
		"$usbnet/bin/dropbearmulti" dropbearkey -t ed25519 -f "$hostkey"
	fi
	authorized="$usbnet/etc/authorized_keys"
	if ! grep -Fqx -f "$key" "$authorized" 2>/dev/null; then
		cat "$key" >>"$authorized"
	fi
	sed '/^USE_WIFI=/d; /^USE_WIFI_SSHD_ONLY=/d; /^USE_OPENSSH=/d; /# Satellite SSH$/d' "$config" >"$config.new"
	cat >>"$config.new" <<'EOF'
USE_WIFI="true"
USE_WIFI_SSHD_ONLY="true"
USE_OPENSSH="false"
SSH_DAEMON_OPTS="$SSH_DAEMON_OPTS -s -j -k -r /var/local/satellite-ssh/host_ed25519" # Satellite SSH
EOF
	mv "$config.new" "$config"
	"$usbnet/bin/usbnetwork"
	[ -s "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null || {
		echo "Wi-Fi SSH failed to start."
		exit 1
	}
fi

echo "Kindle IP: $address"
if [ -s /var/local/satellite-ssh/host_ed25519 ]; then
	"$usbnet/bin/dropbearmulti" dropbearkey -y -f /var/local/satellite-ssh/host_ed25519 |
		awk '/Fingerprint/ {print}'
fi
