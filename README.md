# BubbleloreCam

Use Android phones as **wireless camera sources for OBS** over a local
Wi-Fi/LAN network — **no Android app required**. The phone only needs a modern
browser (Google Chrome). The bridge runs on a Windows 11 computer (and Linux)
inside a self-contained window (embedded WebView2 — no external browser or
console needed), and delivers each phone camera into OBS with low latency over
WebRTC. Multiple phones are supported, each with its own camera number and OBS
Browser Source.

```
                    LOCAL NETWORK

        ┌─────────────────────────────┐
        │          Wi-Fi Router       │
        └──────────────┬──────────────┘
                       │
              ┌────────┴────────┐
              │                 │
             Wi-Fi           Ethernet
              │                 │
              ▼                 ▼
        ┌───────────┐     ┌──────────────┐
        │  Android  │     │ Windows 11   │
        │   Phone   │     │   Computer   │
        │  Chrome   │     │ BubbleloreCam│
        │  Camera   │     │  (WebView2)  │
        └─────┬─────┘     └──────┬───────┘
              │  WebRTC (HTTPS)  │
              └──────────────────►       OBS
                                    ┌─────┴─────┐
                                    │ Browser   │
                                    │ Source    │
                                    └───────────┘
```

## Project Overview

* **Go** application, compiles to a standalone executable.
* Embedded web frontend (`//go:embed`) — no separate HTML files needed.
* On Windows the management UI runs in an **embedded WebView2 window**; no
  external browser and no console window.
* Phone opens a URL (or scans a QR code), grants camera permission in Chrome,
  and streams via **WebRTC**.
* Each phone that connects is assigned a **camera number** (CAM 1, CAM 2, …).
  The Windows app receives the streams with **Pion WebRTC** and fans each
  camera's raw RTP out to its own OBS Browser Source — no transcoding.
* No cloud, no STUN/TURN, no signaling server — everything stays on the LAN.

## Requirements

| Component | Requirement |
|-----------|-------------|
| Computer  | Windows 11 (or Linux), Go 1.24+ to build |
| Phone     | Android with Chrome (Edge/Firefox also work) |
| Network   | Both devices on the **same LAN subnet** |
| OBS       | OBS Studio with Browser Source |

> **Wi-Fi extender setups work too.** Phone → Router ← Extender ← Computer is
> fine as long as the extender runs in **Repeater / Access-Point / Bridge mode**
> (same subnet) and **AP/client isolation** is disabled. If the extender is in
> NAT/Router mode it creates a separate subnet and the phone cannot reach the
> computer directly.

## Architecture

```
Android Chrome                  Go / Pion                    OBS Browser Source
       │                            │                             │
   getUserMedia()                  │                             │
       │                            │                             │
       └───────── WebRTC ──────────►│                              │
              (camera offer)       │                              │
                                   │  relay RTP (no re-encode)    │
                                   ├──────────── WebRTC ──────────►│
                                   │       (send-only offer)      │
                                   │                              ▼
                              stats ─────────────► desktop UI   live video
```

* **Phone → Go:** the browser is the WebRTC *offerer* and sends VP8/VP9/H264.
  Pion answers with a `recvonly` receiver.
* **Go → OBS:** the `/obs` page for the matching camera number establishes a
  second WebRTC connection (*answerer*). The Go bridge relays received RTP
  packets straight into a `TrackLocalStaticRTP` — **no transcoding**, so
  latency stays low.
* **Signaling** uses WebSocket on the same HTTPS server. When a phone
  disconnects and a new one connects, the OBS clients parked on that camera
  number resume automatically.
* **Device memory:** each phone stores a persistent device ID in its browser and
  sends it on connect. The bridge remembers every phone it has seen (stored in
  `devices.json`), shows them in a **Recently Connected** list, and gives a
  returning phone back its original camera number so the OBS URL never changes.

### HTTPS and camera permissions

`getUserMedia()` requires a **secure context**. Plain `http://192.168.x.x` is
not one, so the app generates a self-signed certificate at first run, serves
HTTPS, and installs the **exact** certificate (matched by SHA1 thumbprint) into
the Windows **CurrentUser** root store (no admin), so OBS and the OS trust it
with no warning. If the LAN IP changes, a new certificate is generated and
installed automatically.

**OBS never touches the certificate.** The OBS page is served from the
loopback HTTP server (`http://127.0.0.1:<port+1>/obs`) and Chromium treats
`127.0.0.1` as a secure context, so WebRTC in OBS works with **no TLS at all** —
SSL errors are impossible there.

**The phone** cannot be pre-trusted from a random LAN IP (Android Chrome only
trusts system CAs), so with the self-signed cert you tap `Advanced → Proceed`
once. To remove that warning you need a *real* certificate:

### Real Let's Encrypt certificate (optional, auto-renewing)

Let's Encrypt **cannot issue certificates for IP addresses** — it requires a
public domain name, and the challenge must reach your machine over the
internet. To use it:

1. Own a domain and add a DNS **A record** for a subdomain (e.g. `cam` →
   your public IP) so it resolves to your router. On a phone inside the same
   LAN, use a hosts entry or a DNS record pointing the name at the computer's
   LAN IP so it resolves locally too.
2. Forward inbound **TCP 80** (HTTP-01 challenge) to this computer.
3. In the desktop app **Settings → Public domain**, enter
   `cam.example.com` and restart.

The app uses `autocert` to obtain the certificate from Let's Encrypt and
**renews it automatically**, caching it in `%APPDATA%\LANCameraBridge\acme`.
The phone URL then becomes `https://cam.example.com:<port>/` with no warning.

## Real-time camera effects

The phone page processes every frame on a canvas before it is sent over WebRTC,
so effects appear both in the phone preview **and** in OBS:

* **Enhance** — brightness, contrast, saturation, hue sliders.
* **Presets** — Vivid, Warm, Cool, Sepia, Black & White, Invert, Vintage.
* **Transform** — rotate 0°/90°/180°/270°, mirror, flip.
* **Background** — chroma-key (green or any color) removal with adjustable
  tolerance and a replacement background color. Change the background in
  real-time; no green screen needed for solid-color backgrounds.

## Building

Requires Go 1.24+ and [Task](https://taskfile.dev).

```bash
task build:windows      # dist/lan-camera-bridge.exe (GUI, no console)
task build:windows:debug# dist/lan-camera-bridge-debug.exe (console logging)
task build:linux        # dist/lan-camera-bridge-linux-amd64
task build:linux:arm64  # dist/lan-camera-bridge-linux-arm64
task build:all          # all four targets
task test               # go test ./...
task vet                # go vet ./...
task clean              # remove dist/
```

Or directly on Windows with PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/build-windows.ps1
```

Pure Go, `CGO_ENABLED=0` — cross-compilation from Windows to Linux works with
no extra toolchain. The Windows **GUI** build uses `-H=windowsgui` (no console
window); the **debug** build keeps a console for logging.

## Running

Run `dist/lan-camera-bridge.exe`. A **BubbleloreCam** window opens
(embedded WebView2) showing the desktop management UI (served locally on
`http://127.0.0.1:<port+1>/`). It shows:

```
Phone URL:  https://192.168.x.x:8765/?token=7F92-A81D
OBS URL:    http://127.0.0.1:8766/obs?token=7F92-A81D&camera=1
```

Each connected phone appears as a **camera card** (CAM 1, CAM 2, …) with its own
Copy-OBS-URL button. The **Recently Connected** panel lists every phone the app
has seen, with its camera number, online status and last-seen time, plus
**Reconnect** (reopens the phone page) and **Forget** buttons. A phone that
returns always gets its original camera number back, so OBS Browser Sources
keep working unchanged. The HTTPS server binds to all interfaces on the chosen TCP
port (default `8765`, next available used if busy). The management UI itself is
bound to `127.0.0.1` only.

The camera page is now a **full-screen phone UI** with icon buttons: start/stop,
switch camera, portrait/landscape rotate, and a settings sheet for resolution /
frame rate. When the phone's browser supports `screen.orientation.lock` the
device rotates; otherwise the page rotates itself with CSS.

On Linux (no WebView2) the management UI opens in the default browser instead.

## Android Setup

1. Connect each phone to the **same** Wi-Fi network as the computer.
2. Open the **Phone URL** in Chrome (or scan the QR code shown in the app).
3. Tap `Advanced → Proceed` for the certificate, then `Allow` for the camera.
4. Tap the big **Start** button. Rotate with the rotate button (landscape gives
   the best OBS picture).
5. Use **Switch Camera** for front/back. The settings sheet (gear icon) adds
   resolution, frame rate, quality sliders, effect presets, rotation/mirror and
   chroma-key backgrounds — all applied live in OBS.

## OBS Setup

1. In OBS: Sources → `+` → **Browser**.
2. Paste the **OBS URL** of the matching camera number.
3. Set **Width: 1280**, **Height: 720**, click OK.
4. The phone camera appears. It stays live as long as the phone is streaming.

## Windows Firewall

If the phone cannot reach the computer:

* Allow this app on **private** networks when Windows Firewall asks.
* Or add a manual inbound rule:
  `Windows Security → Windows Defender Firewall → Advanced settings →
  Inbound Rules → New Rule → Port → TCP → (the port shown in the app)`.
* Prefer a **Private** network profile (not Public).

## Troubleshooting

| Symptom | Fix |
|---------|-----|
| Phone cannot open URL | Same LAN? Firewall? VPN off? Guest Wi-Fi / AP isolation off? Extender in bridge mode? Correct IP/port? |
| Camera permission denied | Chrome → site settings → camera → reset, reload. |
| OBS black screen | Phone connected? Camera started? Correct OBS URL *for that camera number*? Browser Source 1280×720? |
| Slow video | Use 5 GHz Wi-Fi, move phone closer, use 720p/30 FPS. |
| Wrong IP shown | Pick the right network interface in **Settings**. |

## Performance

The relay is a zero-transcode, jitter-free pipeline tuned for LAN:

- **Relay:** RTP is forwarded as-is; each OBS peer drains its own bounded
  queue on a separate goroutine, so a slow consumer can never stall the phone
  feed or other cameras. Packets are dropped-oldest, never buffered, keeping
  latency minimal.
- **Phone encoder:** prefers **H.264** (hardware on Android) over VP8/VP9 and
  caps bitrate by resolution (~1.2 / 3 / 6 Mbps for 480p / 720p / 1080p) with
  `maintain-framerate`, so motion stays smooth and the phone stays cool.
- **Canvas:** sized to the *selected* output resolution (never the camera's
  native size, which can be 4K) and drawn only at the target FPS. When no
  effects are active the canvas is bypassed entirely — the raw camera track
  goes straight to the encoder.
- **Instant OBS attach:** the server asks the phone for a keyframe (RTCP PLI)
  the moment an OBS client connects, so the scene appears immediately instead
  of waiting for the next periodic keyframe.
- **Resilient OBS feeds:** the server re-requests a keyframe every ~2s while an
  OBS peer is attached, so any packet hiccup that desyncs a decoder
  self-recovers within 2s — no more freezing until you refresh the scene. As a
  final safety net, the OBS page itself watches for a stalled video and
  automatically recreates the connection (equivalent to refreshing the scene)
  without manual intervention.

## Security

LAN-only tool. The HTTPS port is protected by an access token. **Every camera
has its own unique token** (persisted in
`%APPDATA%\LANCameraBridge\camera_tokens.json`), so CAM 1, CAM 2, ... never
share one — each phone/OBS link is bound to a single camera, and a token is
only accepted for its own camera. Links stay valid across restarts and only
expire when you **Forget** the device (which rotates its token). Do **not**
expose the port to the public Internet.

## Configuration

A JSON config is stored at `%APPDATA%\LANCameraBridge\config.json`
(`~/.config/LANCameraBridge/config.json` on Linux):

```json
{
  "preferred_port": 8765,
  "preferred_interface": "Ethernet",
  "default_resolution": "1280x720",
  "default_fps": 30,
  "url_mode": "static",
  "domain": ""
}
```

`url_mode` — `"static"` (default): every device keeps its **unique, permanent
OBS URL** (`http://127.0.0.1:8766/obs?token=...&camera=N`). Reconnecting a phone
reuses the same camera number, so the link never changes and never expires —
until you click **Forget** on that device in the desktop app, which frees the
camera and makes the old link expire. `"dynamic"`: each connection gets a
fresh camera number, so the OBS URL changes on every reconnect. Switch it in
**Settings → Static camera links**.

## Performance

* 720p @ 30 FPS, low latency (typically well under 200 ms on a good LAN).
* RTP is relayed, never decoded/re-encoded, keeping CPU and memory low.
* Room to grow: 1080p/60 FPS, audio, RTMP/RTSP/SRT/NDI, virtual webcam, OBS
  WebSocket integration.

## Development

* `cmd/lan-camera-bridge/main.go` — entry point.
* `internal/network` — interface/IP/port detection.
* `internal/cert` — self-signed certificate generation + Windows trust store.
* `internal/webrtc` — Pion bridge: phone receivers, OBS senders, RTP fan-out.
* `internal/server` — HTTPS/Loopback servers, HTTP + WebSocket signaling.
* `internal/ui` — embedded WebView2 window (Windows) / browser fallback (Linux).
* `internal/config`, `internal/session`, `internal/logging`.
* `web/` — embedded frontend (desktop UI, camera page, OBS page, help).

## Testing

```bash
go test ./...
go vet ./...
```

Unit tests cover interface filtering, port selection, session tokens, config
round-trips, route/token/QR handling, and WebRTC bridge state.

## Packaging

The release artifact is `dist/lan-camera-bridge.exe` — a single self-contained
file. Copy it to the target Windows machine and run it; no Go, npm, or other
runtimes are required. An installer (Start Menu / Desktop shortcuts, uninstall)
can be added later.

## WebRTC concepts used

* **Signaling** — the JSON over WebSocket used to exchange SDP and ICE before
  media flows. Here: phone offers → Go answers (camera), Go offers → OBS
  answers (OBS page).
* **SDP** — session description carrying codecs, directions, and transport.
* **ICE** — candidate exchange to find a usable path between peers. On a single
  LAN the *host* candidates are sufficient, so **no STUN/TURN** is needed.
* **RTP / RTCP** — the media transport; RTCP carries receiver reports used for
  stats.
* **Pion** — pure-Go WebRTC implementation used on the server side.
* **OBS Browser Source** — an embedded Chromium that plays the OBS page's
  WebRTC stream with zero extra setup.

## License

MIT — see [LICENSE](LICENSE).