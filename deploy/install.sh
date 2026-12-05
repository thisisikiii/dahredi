#!/bin/sh
# Install fleetnfs as a systemd service. Run as root from the repo root
# after building: CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o fleetnfs ./cmd/fleetnfs
set -eu
install -m 0755 fleetnfs /usr/local/bin/fleetnfs
[ -f /etc/default/fleetnfs ] || install -m 0644 deploy/fleetnfs.default /etc/default/fleetnfs
. /etc/default/fleetnfs
mkdir -p "$EXPORT"
install -m 0644 deploy/fleetnfs.service /etc/systemd/system/fleetnfs.service
# systemd doesn't expand variables in ReadWritePaths, so write the path.
mkdir -p /etc/systemd/system/fleetnfs.service.d
printf '[Service]
ReadWritePaths=%s
' "$EXPORT" > /etc/systemd/system/fleetnfs.service.d/export.conf
systemctl daemon-reload
systemctl enable --now fleetnfs
systemctl --no-pager status fleetnfs | head -5
