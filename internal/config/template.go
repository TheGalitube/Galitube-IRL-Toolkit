package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"text/template"
)

// render writes the whole file, so the explanations survive a save from the
// dashboard.
func render(c Config) ([]byte, error) {
	var b bytes.Buffer
	err := file.Execute(&b, c)
	return b.Bytes(), err
}

// quote returns a TOML string. JSON uses the same escape sequences.
func quote(s string) (string, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(s)
	return strings.TrimSpace(b.String()), err
}

var file = template.Must(template.New("").Funcs(template.FuncMap{"q": quote}).Parse(text))

const text = `# Galitube IRL Toolkit
# This file contains secret keys. Do not share it and do not show it on stream.
# You can change most settings in the dashboard. It rewrites this file, so your
# own comments are lost. After manual changes: "galirl check", then restart galirl.

[server]
# Dashboard. Without HTTPS it only answers devices in your home network or
# Tailscale. "127.0.0.1:18088" limits it to "tailscale serve" or a proxy.
http = {{q .Server.HTTP}}
# true = also answer devices on the internet without HTTPS. Your password and
# keys are then sent unencrypted. Better use Tailscale or a domain.
public_http = {{.Server.PublicHTTP}}
# Your own domain adds automatic HTTPS (Let's Encrypt) on the https port.
# By setting it you accept the Let's Encrypt terms of service.
domain = {{q .Server.Domain}}
https = {{q .Server.HTTPS}}
# The address you use to open the dashboard, e.g. "https://pi.your-net.ts.net"
public_url = {{q .Server.PublicURL}}
# The address for your phone and OBS (IP or domain), only used on the setup page.
media_host = {{q .Server.MediaHost}}
# Ingest. Empty = off (srtla and rtmp only).
# To offer a port only inside Tailscale: "100.x.y.z:15001"
srtla = {{q .Server.SRTLA}}   # UDP, bonded connections (Moblin, IRL Pro)
srt   = {{q .Server.SRT}}   # UDP, single connection, and where OBS picks up the video
rtmp  = {{q .Server.RTMP}}   # TCP, GoPro/DJI and the finished stream from OBS
# Buffer against dropouts. More = more stable, but more delay.
latency = "{{.Server.Latency}}"
data_dir = {{q .Server.DataDir}}

[auth]
password_hash = {{q .Auth.PasswordHash}}   # change it with "galirl password"
bridge_token = {{q .Auth.BridgeToken}}
bot_token = {{q .Auth.BotToken}}

# For more cameras, copy this block and use new keys
# ("galirl key" creates one).
{{range $i, $c := .Cameras}}[[camera]]
name = {{q .Name}}
publish_key = {{q .PublishKey}}   # the phone sends with this key
read_key = {{q .ReadKey}}      # OBS picks up the video with this key
{{if not $i}}# Optional encryption (10 to 79 characters). It also makes apps work that
# cannot send a stream ID.
{{end}}passphrase = {{q .Passphrase}}

{{end}}[switcher]
camera = {{q .Switcher.Camera}}
scene_live = {{q .Switcher.SceneLive}}
scene_weak = {{q .Switcher.SceneWeak}}
scene_offline = {{q .Switcher.SceneOffline}}
live_kbps = {{.Switcher.LiveKbps}}
weak_kbps = {{.Switcher.WeakKbps}}
live_loss_percent = {{.Switcher.LiveLoss}}
weak_loss_percent = {{.Switcher.WeakLoss}}
live_after = "{{.Switcher.LiveAfter}}"
weak_after = "{{.Switcher.WeakAfter}}"
offline_after = "{{.Switcher.OfflineAfter}}"

# Multistream: OBS sends here once, galirl forwards to every target.
[output]
key = {{q .Output.Key}}

{{range .Output.Targets}}[[output.target]]
name = {{q .Name}}
url = {{q .URL}}
key = {{q .Key}}
enabled = {{.Enabled}}

{{end}}[streamerbot]
enabled = {{.StreamerBot.Enabled}}
address = {{q .StreamerBot.Address}}   # runs on the OBS PC
password = {{q .StreamerBot.Password}}                      # only if set in Streamer.bot

[alerts]
discord_webhook = {{q .Alerts.DiscordWebhook}}

[history]
keep_days = {{.History.KeepDays}}
`
