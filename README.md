# Kindle satellite

Shows a web page on a jailbroken Kindle Paperwhite and makes the Kindle a
Home Assistant device. Two programs:

- **renderer** runs in a container. It loads the page in headless
  Chromium, sends the changed part of the screen to the Kindle once the
  page is quiet, replays the Kindle's touches into the page, and publishes
  the Kindle to Home Assistant over MQTT.
- **satellite** runs on the Kindle. It dials the renderer, draws its frames
  with [FBInk](https://github.com/NiLuJe/FBInk), sends raw touches, battery
  and front light, and sleeps and wakes the Kindle through powerd.

```
Kindle (satellite)                         container (renderer)
  touch evdev ──── touch points ──WS──▶  Chromium tab: the page
  FBInk ◀── PNG of the changed area ──   screencast → 16 grays → diff
  powerd, battery, front light ─state─▶  window.kindle ◀─▶ page
                ◀── set_light, sleep ──  MQTT ◀─▶ Home Assistant
```

## Commands

```sh
go test -p 2 ./...                     # tests; the Chromium test skips without chromium in PATH
./scripts/package.sh config.local.yaml # build dist/ for the Kindle
docker build -t kindle-renderer .      # renderer image
go run ./cmd/renderer -config renderer.yaml -v
go run ./cmd/satellite -config config.yaml -png /tmp/frame.png -v  # the Kindle side on a PC
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs the format
check, vet and tests, and on `main` pushes the renderer image to
`ghcr.io/<owner>/kindle-satellite` tagged `latest` and with the commit SHA.

`-png` writes each frame to a file instead of the panel, so the two
programs can run together on a PC. [examples/demo.html](examples/demo.html)
is a page that uses every Kindle control; point `page.url` at it with a
`file://` URL to try the setup without a real dashboard.

## Renderer

Copy [renderer.example.yaml](renderer.example.yaml). The token in
`token_file` is the shared secret the Kindle sends (`openssl rand -hex 24`).
Environment variables override the secret files: `RENDERER_KINDLE_TOKEN`
and `RENDERER_MQTT_PASSWORD`.

In the container:

- The image runs `renderer -config /etc/renderer/renderer.yaml` as UID
  1000 and listens on 8080: the Kindle connects to `/v1/kindle`, probes
  use `/healthz`.
- Set `browser.no_sandbox: true` unless the pod may create user
  namespaces; Chromium's sandbox needs them.
- Set `TZ` (for example `Europe/Berlin`): the page's clock uses the
  container's time zone.
- Put the WebSocket behind TLS (an ingress with `wss://`). The token and
  every touch cross Wi-Fi.
- One renderer serves one Kindle. A new connection replaces the old one.

Frames: after the page draws, the renderer waits `frames.quiet` for it to
settle, but never more than `frames.max_wait`, then sends the bounding box
of the changed pixels as a 16-gray PNG. The Kindle acknowledges each frame
before the next goes out, so a busy page cannot queue refreshes. While a
finger is down, frames use the two-level DU waveform (fast, no grays); 400
ms after the last finger lifts, the area they covered gets a 16-level
refresh. Every `frames.full_refresh_every` partial refreshes the whole
panel flashes once to clear ghosting.

## The page

The renderer opens the page at the Kindle's resolution (1072×1448 on a
PW3/PW4), with touch emulation and `prefers-reduced-motion: reduce`. Each
document gets `window.kindle`:

| | |
| --- | --- |
| `kindle.state` | `{connected, asleep, battery, charging, light, width, height}`; `battery` and `light` are percentages or `null` until the Kindle reports them |
| `kindle.addEventListener("state", e => …)` | `e.detail` is the new state |
| `kindle.setLight(percent)` | sets the front light |
| `kindle.sleep()` | puts the Kindle to sleep |

While the Kindle goes to sleep `<html>` has the class `kindle-asleep`. The
renderer gives the page between 1 and 4 s to draw its sleep screen, which stays
on the panel while the Kindle sleeps.

E-ink rules for the page: no animations or spinners (each frame is a panel
refresh), redraw clocks once a minute, give buttons an `:active` style so a
tap shows at once, and design in black, white and a few grays. The panel
shows 16 levels without dithering, so photos band. Emoji need the emoji
font in the image.

## Home Assistant

With `mqtt.url` set, the renderer announces the device `device_name`
through MQTT discovery and keeps it updated:

| Entity | |
| --- | --- |
| `sensor.<device_id>_battery` | battery % |
| `binary_sensor.<device_id>_charging` | charging |
| `sensor.<device_id>_status` | `awake`, `asleep` or `offline` |
| `light.<device_id>_frontlight` | front light with brightness |
| `button.<device_id>_sleep` | sleep now |
| `button.<device_id>_wake` | wake: at once if awake, at the next scheduled wake if suspended |

The entities are unavailable while the renderer is down. A light change
made while the Kindle is suspended is applied when it next wakes.

## Kindle

The Kindle needs a current jailbreak (WinterBreak2 for a PW4 on 5.16.2; see
[kindlemodding.org](https://kindlemodding.org/jailbreak-wizard.html)). It
installs FBInk at `/mnt/us/libkh/bin/fbink` and runs `.sh` files in
`documents/` as "scriptlets" from the library. KUAL is not used.

1. Copy [config.example.yaml](config.example.yaml) to `config.local.yaml`,
   set `renderer.url`, and run `./scripts/package.sh config.local.yaml`.
2. Copy `dist/satellite/` and `dist/documents/` to the root of the
   Kindle's USB storage. Put the renderer's token in `satellite/token`.
3. Open "Satellite dashboard" from the library. Hold a finger in the top
   right corner for 3 s to return to the Kindle UI. The log is
   `satellite/satellite.log`.

Without the renderer the Kindle keeps the last frame and prints
"Renderer non raggiungibile" at the bottom after 15 s; it reconnects on
its own.

### Sleep

- The power button, `kindle.sleep()`, the Home Assistant button, or
  `power.idle_sleep` without a touch while on battery put the Kindle to
  sleep. The page's sleep screen stays on the panel.
- powerd suspends about a minute later. The Kindle sets an RTC alarm for
  `power.wake_every`, wakes, reconnects, takes the current page and a
  pending light change, and suspends again, unless Home Assistant asked it
  to wake.
- The power button wakes it. Touch does not wake a suspended Kindle.

### Deploy over Wi-Fi

On a jailbroken PW4 with USBNetwork installed, copy
`kindle/wifi/satellite-wifi-ssh.sh` into `documents/` and your SSH public key
to `satellite/ssh-client.pub`. With the Kindle on Wi-Fi, open **Satellite
Wi-Fi SSH**. It enables public-key SSH access and displays the Kindle's IP
address and host key fingerprint. Verify the fingerprint when connecting.
Run the scriptlet again after a reboot to start SSH for that session.

Use `ssh root@KINDLE_IP 'cat /mnt/us/satellite/satellite.log'` to read the
log. Use `scp` to copy updated files to `/mnt/us/satellite/`, then launch
the dashboard from the library.

## Protocol

The Kindle dials `wss://…/v1/kindle` with `Authorization: Bearer
<token>` ([internal/protocol](internal/protocol/protocol.go)). Text
messages are JSON:

| Direction | `type` | |
| --- | --- | --- |
| Kindle → | `hello` | first message: screen size, battery, light, and why it connected (`start`, `button`, `timer`) |
| Kindle → | `state` | battery, charging or light changed |
| Kindle → | `touch` | the fingers down now, in screen pixels; none means all lifted |
| Kindle → | `ack` | frame `seq` is on the panel |
| Kindle → | `sleep_request` | power button or idle timer |
| → Kindle | `set_light` | front light in percent |
| → Kindle | `sleep` | suspend; the sleep screen is drawn |
| → Kindle | `stay` | after a timer wake, stay awake |

Frames are binary messages: a 14-byte header (version, waveform, seq, x,
y, width, height, big-endian) and the PNG, which the Kindle hands to FBInk
without decoding.

## Decisions

- **Render elsewhere.** A real browser draws the page, so the dashboard is
  ordinary web code and the Kindle needs no UI code, fonts or Home
  Assistant client. The cost is latency: a tap travels to the renderer and
  back before the panel changes.
- **The Kindle dials out.** No listening port or firewall rule on the
  Kindle, and its changing IP does not matter.
- **Go for both.** One protocol package, and a static ARM binary with no
  Kindle toolchain and no dependency on the firmware's libc.
- **FBInk CLI for output.** FBInk knows each Kindle's refresh ioctls and
  waveforms. One process per frame costs tens of milliseconds, small next
  to an e-ink refresh.
- **The Kindle window manager is paused** while the dashboard runs.
  `start.sh` resumes it and returns to the library on exit.

## Status

Verified on a PC: the protocol and both programs end to end (frames,
waveforms, touches, light, sleep and timer wake against fakes of powerd
and the page), Chromium change detection, touch replay and
`window.kindle`, the container image with MQTT discovery against a local
Mosquitto.

Not yet verified on the Kindle: the new binary on the device, the RTC
wake cycle (`rtcWakeup` set at `readyToSuspend`, `deferSuspend` during a
timer wake, Wi-Fi after resume), and touch latency over Wi-Fi.
