# Design

## Goal

A self-hosted server for IRL streams that is light enough for a Raspberry Pi. OBS
runs on the streamer's PC, so the server never encodes video. It receives,
forwards, measures and controls.

```
Moblin / IRL Pro ──SRTLA/SRT──┐
GoPro / DJI ────────RTMP──────┤
                              ▼
                   ┌── galirl (Pi) ───────────┐
Phone browser ◄───►│ ingest · switcher        │──► Discord
                   │ dashboard · history      │
                   │ multistream              │──► Twitch / YouTube / Kick
                   └──▲────────┬────────▲─────┘
               control│   video│(SRT)   │finished stream (RTMP)
                   ┌──┴────────▼────────┴──────┐
                   │ PC: OBS + bridge source   │
                   │ Streamer.bot → Speaker.bot│
                   └───────────────────────────┘
```

## Packages

| Package | Job |
|---|---|
| `cmd/galirl` | command line, first start, HTTPS |
| `internal/config` | TOML file, validation, keys |
| `internal/srtla` | joins bonded links into one SRT stream |
| `internal/ingest` | accepts SRT and RTMP, checks keys, serves OBS, measures |
| `internal/switcher` | live/weak/offline state machine, no network code |
| `internal/bridge` | talks to the browser source in OBS |
| `internal/restream` | copies the finished stream to every target |
| `internal/history`, `internal/alert` | stream history, Discord |
| `internal/web` | API, login and the embedded dashboard |
| `internal/server` | runs the app and restarts it when settings change |
| `internal/app` | connects all of the above, ticks once per second |
| `dev/demo`, `dev/phone` | simulated phone and OBS for development |

## Decisions

- **One program, one config file.** No database, no Node, no second service.
- **The bridge connects out from OBS.** It is a browser source that uses the
  `window.obsstudio` API, so the PC needs no open port and OBS WebSocket is not
  exposed. It also reaches Streamer.bot on `127.0.0.1`.
- **No chatbot in the server.** Streamer.bot already supports Twitch, YouTube and
  Kick. The server only offers a small HTTP API with its own token.
- **RTMP input is remuxed to MPEG-TS.** OBS always uses the same kind of source.
- **The switcher leaves other scenes alone.** It only acts while one of its three
  scenes is active.
- **Each multistream target has its own queue.** A slow or broken target skips to
  the next keyframe and reconnects without affecting the others.
- **The key decides everything.** A key in the stream ID determines the camera and
  whether the client may send or read.
- **Settings are saved to the same file.** The dashboard rewrites `galirl.toml` and the
  app restarts inside the process, on the same ports. Logins survive this. Saved
  secrets such as stream keys are never sent back to the browser.
- **Plain HTTP is local only.** Without HTTPS the dashboard answers only loopback,
  private networks, Tailscale and the server's own IPv6 subnet. `public_http` turns
  this off for people who accept the risk.

## Not included

OBS on the server, transcoding, recording, GPS overlays, moderator accounts, and
several streamers on one server.
