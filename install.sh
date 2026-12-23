#!/bin/sh
# Installs or updates galirl as a service on Raspberry Pi OS, Debian or Ubuntu:
#
#   curl -fsSL https://raw.githubusercontent.com/TheGalitube/Galitube-IRL-Toolkit/main/install.sh | sudo sh
#
# Remove it again (keeps your configuration):
#
#   curl -fsSL https://raw.githubusercontent.com/TheGalitube/Galitube-IRL-Toolkit/main/install.sh | sudo sh -s uninstall
#
# Optional: GALIRL_VERSION=v1.2.3 picks a version, GALIRL_PASSWORD sets the
# dashboard password without asking.
set -eu

REPO="https://github.com/TheGalitube/Galitube-IRL-Toolkit"
CONF=/etc/galirl/galirl.toml

die() { echo "Error: $*" >&2; exit 1; }

uninstall() {
  systemctl disable -q --now galirl 2>/dev/null || true
  rm -f /etc/systemd/system/galirl.service /etc/sysctl.d/90-galirl.conf /usr/local/bin/galirl
  systemctl daemon-reload
  echo "galirl is removed. Your configuration and stream history are still in"
  echo "/etc/galirl and /var/lib/galirl."
}

download() {
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    armv6l | armv7l) arch=arm ;;
    *) die "there is no package for this processor ($(uname -m))" ;;
  esac
  if [ -n "${GALIRL_URL:-}" ]; then base="$GALIRL_URL"
  elif [ -n "${GALIRL_VERSION:-}" ]; then base="$REPO/releases/download/$GALIRL_VERSION"
  else base="$REPO/releases/latest/download"; fi
  file="galirl-linux-$arch.tar.gz"
  echo "Downloading $base/$file"
  curl -fsSL -o "$TMP/$file" "$base/$file" || die "download failed"
  curl -fsSL -o "$TMP/SHA256SUMS" "$base/SHA256SUMS" || die "download failed"
  (cd "$TMP" && grep " $file\$" SHA256SUMS | sha256sum -c - >/dev/null) || die "the download is damaged (checksum mismatch)"
  tar -xzf "$TMP/$file" --no-same-owner -C "$TMP"
}

main() {
  [ "$(id -u)" = 0 ] || die "please run this with sudo"
  command -v systemctl >/dev/null || die "this installer needs systemd. Use the Docker image instead"
  if [ "${1:-}" = uninstall ]; then uninstall; return; fi
  command -v curl >/dev/null || die "curl is missing (apt install curl)"

  TMP="$(mktemp -d)"
  trap 'rm -rf "$TMP"' EXIT
  download
  "$TMP/galirl" version >/dev/null 2>&1 || die "this package does not run on this machine ($(uname -m))"

  id galirl >/dev/null 2>&1 || useradd --system --home-dir /var/lib/galirl --shell /usr/sbin/nologin galirl
  install -m 755 "$TMP/galirl" /usr/local/bin/galirl.new
  mv /usr/local/bin/galirl.new /usr/local/bin/galirl
  install -d -m 700 -o galirl -g galirl /etc/galirl

  if [ ! -f "$CONF" ]; then
    # With "curl | sh" stdin is the script itself, so ask on the terminal.
    # Without a terminal, galirl generates a password and prints it.
    if (: </dev/tty) 2>/dev/null; then galirl init -config "$CONF" </dev/tty
    else galirl init -config "$CONF" </dev/null; fi
    sed -i 's|^data_dir = .*|data_dir = "/var/lib/galirl"|' "$CONF"
  fi
  chown galirl:galirl "$CONF" # the dashboard changes it
  chmod 600 "$CONF"
  galirl check -config "$CONF"

  # Larger network buffers against packet loss during short load peaks.
  mkdir -p /etc/sysctl.d
  printf 'net.core.rmem_max = 4194304\nnet.core.wmem_max = 4194304\n' >/etc/sysctl.d/90-galirl.conf
  sysctl -q -p /etc/sysctl.d/90-galirl.conf 2>/dev/null || echo "Note: could not set the network buffers."

  install -m 644 "$TMP/galirl.service" /etc/systemd/system/galirl.service
  systemctl daemon-reload
  systemctl enable -q galirl
  systemctl restart galirl
  sleep 1
  systemctl is-active -q galirl || { journalctl -u galirl -n 20 --no-pager; die "galirl did not start"; }

  ip="$(hostname -I 2>/dev/null | cut -d' ' -f1)" || true
  echo
  echo "galirl $(galirl version) is running."
  port="$(sed -n 's/^http *= *".*:\([0-9]*\)".*/\1/p' "$CONF")"
  echo "  Dashboard:  http://${ip:-<this machine>}:${port:-18088}"
  echo "  Settings:   in the dashboard, or $CONF"
  echo "  Log:        journalctl -u galirl -f"
}

main "$@"
