#!/bin/sh
# Device-side application install. Stage this directory plus routerd,
# auth.json, server.crt and server.key privately. Does not flash firmware.
set -eu
test "$(id -u)" = 0
tr '\000' '\n' < /proc/device-tree/compatible | grep -qx 'thwc,ufi001c'
test ! -e /var/lib/ufi-router-control/pending.json || {
    echo 'Confirm or recover the unfinished settings transaction first.' >&2
    exit 1
}
cd "$(dirname "$0")"
test -x routerd
for file in auth.json server.crt server.key; do test -s "$file"; done
./routerd probe >/dev/null
nft -c -f management.nft
getent group ufi-router >/dev/null || groupadd --system ufi-router
id ufi-router >/dev/null 2>&1 || useradd --system --gid ufi-router --no-create-home --shell /usr/sbin/nologin ufi-router
for service in ufi-router-web.service ufi-router-terminal.service ufi-router-helper.service; do
    if systemctl cat "$service" >/dev/null 2>&1; then systemctl stop "$service"; fi
done
install -d -m 0755 /usr/local/lib/ufi-router /etc/ufi-router
install -d -m 0750 -o root -g ufi-router /etc/ufi-router/tls
install -m 0755 routerd /usr/local/lib/ufi-router/routerd
install -m 0640 -o root -g ufi-router auth.json /etc/ufi-router/auth.json
install -m 0640 -o root -g ufi-router server.key /etc/ufi-router/tls/server.key
install -m 0644 server.crt /etc/ufi-router/tls/server.crt
install -m 0644 management.nft /etc/ufi-router/management.nft
install -d -m 0755 /etc/NetworkManager/dispatcher.d
install -m 0755 90-ufi-wifi-management /etc/NetworkManager/dispatcher.d/90-ufi-wifi-management
install -m 0644 ufi-management-firewall.service ufi-router-helper.service ufi-router-web.service ufi-router-terminal.service /etc/systemd/system/
install -m 0644 msm-firmware-loader.service /etc/systemd/system/
install -d /etc/systemd/system/ssh.service.d /etc/systemd/journald.conf.d
install -m 0644 ssh-management.conf /etc/systemd/system/ssh.service.d/ufi-management.conf
install -m 0644 journald-router.conf /etc/systemd/journald.conf.d/router.conf
systemctl daemon-reload
systemctl enable --now ufi-management-firewall.service ufi-router-helper.service ufi-router-terminal.service ufi-router-web.service
systemctl restart systemd-journald.service
systemctl is-active ufi-management-firewall.service ufi-router-helper.service ufi-router-terminal.service ufi-router-web.service
