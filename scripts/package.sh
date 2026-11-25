#!/bin/sh
# Build the ARM binary and assemble dist/, which mirrors the Kindle's USB root.
set -eu

if [ "$#" -gt 1 ]; then
	echo "usage: $0 [config.yaml]" >&2
	exit 2
fi
config=
if [ "$#" -eq 1 ]; then
	case "$1" in
		/*) config="$1" ;;
		*) config="$PWD/$1" ;;
	esac
	if [ ! -f "$config" ]; then
		echo "config not found: $config" >&2
		exit 1
	fi
fi
cd "$(dirname "$0")/.."

mkdir -p dist/satellite/bin dist/documents
bin=$(mktemp dist/satellite/bin/.satellite-XXXXXX)
trap 'rm -f "$bin"' EXIT
# GOARM=7 covers every Paperwhite. The static binary can run with either
# the firmware's soft-float or hard-float libc.
GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 \
	go build -trimpath -ldflags="-s -w" -o "$bin" ./cmd/satellite
chmod +x "$bin"
mv -f "$bin" dist/satellite/bin/satellite

cp kindle/satellite/bin/start.sh kindle/satellite/bin/stop.sh dist/satellite/bin/
rm -f dist/documents/satellite-demo.sh
cp kindle/documents/*.sh dist/documents/
chmod +x dist/satellite/bin/*.sh dist/documents/*.sh
if [ -n "$config" ]; then
	if ! [ "$config" -ef dist/satellite/config.yaml ]; then
		cp "$config" dist/satellite/config.yaml
	fi
elif [ ! -f dist/satellite/config.yaml ]; then
	cp config.example.yaml dist/satellite/config.yaml
fi

echo "built dist/ (copy satellite/ and documents/ to the Kindle root)"
