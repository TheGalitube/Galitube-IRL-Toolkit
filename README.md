# Galitube IRL Toolkit

Your own IRL streaming server. Your phone streams to it, and OBS on your PC picks
up the video. When your connection gets bad, OBS switches to a BRB scene by itself
and comes back once the video is stable.

The server never encodes video, so it is light enough for a Raspberry Pi.

- **Ingest:** SRTLA (Wi-Fi and mobile data bonded), SRT and RTMP, with several cameras if you like
- **Automatic scenes:** switches between Live, Weak and BRB
- **Phone dashboard:** bitrate per link, scenes, start and stop the stream
- **Set up in the browser:** stream keys, cameras, scenes and alerts, no config file needed
- **Multistream:** OBS sends once, the server forwards to Twitch, YouTube and Kick
- **Chat commands and voice alerts** through your own Streamer.bot and Speaker.bot
- **Discord alerts** and a history of every stream

> **Early version.** Tested with simulated phones, OBS and platforms. Please try it
> in a private stream first, and open an issue if something breaks.

## 1. Install

Pick one. Both run on every Raspberry Pi and on normal servers.

### Docker

```bash
docker run -d --name galirl --restart unless-stopped -p 15000:15000/udp -p 15001:15001/udp -p 11935:11935 -p 18088:18088 -v galirl:/data ghcr.io/thegalitube/galirl
```

The first start creates your keys and a dashboard password. Show it:

```bash
docker logs galirl
```

To choose the password yourself, add `-e GALIRL_PASSWORD=...` before the image
name. There is also a [compose.yaml](compose.yaml).

### Installer (Raspberry Pi OS, Debian, Ubuntu)

```bash
curl -fsSL https://raw.githubusercontent.com/TheGalitube/Galitube-IRL-Toolkit/main/install.sh | sudo sh
```

It asks for a dashboard password and sets up a system service. Run the same command
again to update. To remove it, run it with `| sudo sh -s uninstall`.

### Then

Open `http://<server address>:18088` on your phone or PC.

Without HTTPS the dashboard only answers devices in your home network or in
Tailscale. Use one of the options in section 3 to reach it from anywhere.

### Try it without a server

Simulated phone, needs [Go](https://go.dev/dl/):

```bash
go run ./dev/demo
```

## 2. Set it up in the dashboard

After the first login, **Getting started** walks you through the remaining steps.
Everything you usually need is on the **Settings** page:

- stream keys and servers for Twitch, YouTube, Kick and others
- cameras, passphrases and new keys
- scene names and when to switch
- Streamer.bot and Discord
- addresses, your own domain, buffer and dashboard password

Saving restarts the server inside the running program, which takes a few seconds.
The dashboard warns you if you are on air. It never shows saved stream keys,
webhooks or the Streamer.bot password again.

Only the ports are set in the configuration file. You can also edit everything else
there:

| | Docker | Installer |
|---|---|---|
| Edit | `docker run --rm -it -v galirl:/data alpine vi /data/galirl.toml` | `sudo nano /etc/galirl/galirl.toml` |
| Check | `docker exec galirl galirl check` | `sudo galirl check` |
| Apply | `docker restart galirl` | `sudo systemctl restart galirl` |
| Log | `docker logs -f galirl` | `journalctl -u galirl -f` |
| Forgot password | `docker exec -it galirl galirl password` | `sudo galirl password` |

After setting a forgotten password, apply it as shown above.

To update the Docker version, run `docker pull ghcr.io/thegalitube/galirl`, then
`docker rm -f galirl`, then the `docker run` command again. Your settings are kept
in the `galirl` volume.

Installed v0.1.0? Your configuration keeps the old ports 5000, 5001, 1935 and 8088.
With Docker, either keep them in the `-p` options or change them to the new ones in
`galirl.toml` first.

## 3. Make it reachable

| Who | Protocol | Port | How |
|---|---|---|---|
| Phone, bonded | SRTLA | UDP 15000 | port forwarding in your router |
| Phone, one link | SRT | UDP 15001 | Tailscale or port forwarding |
| GoPro, DJI | RTMP | TCP 11935 | Tailscale or port forwarding |
| OBS | SRT and RTMP | UDP 15001, TCP 11935 | home network or Tailscale |
| Dashboard, bridge | HTTPS | | home network, `tailscale serve` or your own domain |

**Bonding very likely does not work over Tailscale** (not tested yet). SRTLA uses
Wi-Fi and mobile data separately, and Tailscale turns both into a single tunnel.
Plan for a public UDP port if you want bonded streams.

RTMP is not encrypted. If possible, only offer it in your home network or over
Tailscale.

### Dashboard over Tailscale

Turn on HTTPS certificates in the Tailscale admin console once, then run this on
the server:

```bash
sudo tailscale serve --bg 18088
```

Enter the address it shows as **Dashboard address** in the settings.

### Dashboard on your own domain

Enter it as **Own domain with HTTPS** in the settings and forward TCP 443. With
Docker, also add `-p 443:443` to the `docker run` command. The server gets its certificate from Let's Encrypt.
By setting a domain you accept their terms of service.

### Dashboard on a public IP without HTTPS

Not recommended: your password and keys then cross the internet unencrypted. If you
want it anyway, turn on **Allow access from the internet without HTTPS** in the
settings. If you cannot reach the dashboard yet, for example on a VPS:

- **New Docker install:** add `-e GALIRL_PUBLIC_HTTP=1` before the image name.
- **New install with the installer:** end the command with `| sudo GALIRL_PUBLIC_HTTP=1 sh`.
- **Already installed:** set `public_http = true` in `galirl.toml` and restart.

### No public port (CGNAT, DS-Lite)

If your provider does not let connections in, use a small VPS. Either run galirl
there, or let the VPS forward only UDP 15000 to your Pi over Tailscale. For the
second option, run this on the VPS, where `100.x.y.z` is the Pi's Tailscale address:

```bash
sudo sysctl -w net.ipv4.ip_forward=1
```

```bash
sudo iptables -t nat -A PREROUTING -p udp --dport 15000 -j DNAT --to-destination 100.x.y.z:15000
```

```bash
sudo iptables -t nat -A POSTROUTING -p udp -d 100.x.y.z --dport 15000 -j MASQUERADE
```

These rules last until the VPS restarts.

## 4. Set up OBS

The dashboard lists every address ready to copy on the **Connect** page. First enter **Address for phone and OBS** in the settings, so it
shows the address your phone can reach.

1. Create three scenes: `IRL Live`, `IRL Weak` and `IRL BRB`.
2. Add a **Media Source** to `IRL Live` and turn off "Local File". Paste the input
   and the input format from the dashboard. Turn off "Restart playback when source
   becomes active" and set the reconnect delay to 1 or 2 seconds.
3. Add the same source to `IRL Weak`, for example with a note on screen.
4. Add a **Browser Source** with the bridge URL to any scene. Set its page
   permissions to **full access**. "Shutdown source when not visible" and "Refresh
   browser when scene becomes active" must be off.
5. Your scenes should now appear in the dashboard.

Automatic switching only acts while one of the three IRL scenes is active. If you
switch to "Private", it stays there until you switch back yourself.

## 5. Set up your phone

Enter the SRTLA address from the dashboard in Moblin or IRL Pro. Use H.264 or H.265
video with AAC audio. If an app cannot send a stream ID, set a passphrase for the
camera in the settings and enter it in the app as well.

## 6. Multistream

Enter your stream keys in the settings. In OBS, choose the service
**Custom** and copy the server and stream key from the dashboard. You can then turn
targets on and off in the dashboard.

- Every target gets the same bitrate, so the lowest platform limit applies to all.
- The server needs your bitrate in upload for each target. Three targets at 6 Mbit/s need 18 Mbit/s.
- Do not also use a multistream plugin in OBS for the same target.

## 7. Streamer.bot and Speaker.bot

Turn on **Use Streamer.bot** in the settings, and start the server in Streamer.bot
under **Servers/Clients → WebSocket Server**. Leave it on `127.0.0.1`.

**From the server to chat.** Create actions with exactly these names. Leave out the
ones you do not need.

| Action | When | Variables |
|---|---|---|
| `IRL Live` | video is stable | `%bitrate%` (kbit/s), `%loss%`, `%state%` |
| `IRL Weak` | video is weak | same |
| `IRL Offline` | video is gone | same |
| `IRL Target Failed` | a platform has a problem | `%target%`, `%error%` |

Use "Send Message" for chat and "Speak" for Speaker.bot, for example. Then trigger
each action once and check that you see a number instead of `%bitrate%`. According to
the Streamer.bot docs, "Send Message" for YouTube does not support variables, so use
plain text there.

**From chat to the server.** Create an action with **Fetch URL** for each command:
URL and header from the dashboard, variable name `irl`, "Parse result as JSON" on.
Reply with "Send Message" and `%irl.text%`.

| Command | Effect |
|---|---|
| `!bitrate` | tells bitrate, loss and ping |
| `!scene brb` | switches the scene (`live`, `weak`, `brb` or a scene name) |
| `!auto off` | turns automatic switching off or on |
| `!start`, `!stop` | starts or ends the stream |

**Important:** set in Streamer.bot who may use each command. Without a limit,
everyone in chat can, including `!stop`.

## Troubleshooting

| You see | Try |
|---|---|
| "connection refused (wrong key…)" in the log | copy the address from the dashboard again |
| OBS is not connected | reload the bridge source in OBS and read its red message |
| Bridge needs full access | change the page permissions of the browser source |
| Video stutters despite a good bitrate | raise the buffer in the settings, for example to 3 seconds |
| A target failed | check its URL and stream key, the other targets keep running |
| "Without HTTPS, the dashboard only answers…" | use Tailscale or a domain, see section 3 |

## Contributing

Issues and pull requests are welcome. [docs/design.md](docs/design.md) explains how
everything fits together. Before you open a pull request:

```bash
go vet ./... && go test -race ./...
```

`./deploy/build.sh` builds the packages. Pushing a tag such as `v0.1.0` publishes a
release and the Docker image.

## License

GPL-3.0, with one part under AGPL-3.0. Details in [LICENSES.md](LICENSES.md). This
project is not affiliated with IRLToolkit, OBS, Streamer.bot or the platforms named.
