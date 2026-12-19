#!/bin/sh
# Migration from this unit's working Debian. Writes only the inactive Alpine
# tree. The source/configuration keys stay on the unit and never enter argv.
set -eu
r=/srv/ufi-alpine/root
source=/srv/ufi-alpine/deploy
[ "$(id -u)" = 0 ]
[ ! -L "$r" ]
[ "$(cat "$r/etc/alpine-release")" = 3.24.4 ]
test ! -e "$r/etc/ufi-router/alpine-root.json"
test -x "$r/usr/bin/nmcli"
test -x "$r/usr/sbin/avahi-daemon"
test -x "$source/routerd"
test -x "$source/alpine-init"
test -s /etc/ufi-router/ca.crt
install -d -m 755 "$r/usr/local/lib/ufi-router" "$r/etc/ufi-router" "$r/etc/NetworkManager/conf.d" "$r/lib/firmware" "$r/lib/modules"
install -d -m 755 "$r/boot" "$r/proc" "$r/sys" "$r/dev" "$r/run"
install -d -m 755 "$r/etc/udev/rules.d"
install -m 644 "$source/99-nm-usb0.rules" "$r/etc/udev/rules.d/99-nm-usb0.rules"
install -d -m 700 "$r/etc/NetworkManager/system-connections" "$r/root/.ssh" "$r/var/lib/ufi-router-control"
install -d -m 700 "$r/.debian"
install -m 755 "$source/routerd" "$r/usr/local/lib/ufi-router/routerd"
install -m 755 "$source/alpine-init" "$r/usr/local/lib/ufi-router/alpine-init"
for name in ufi-firmware ufi-usb-gadget ufi-management-firewall ufi-router-helper ufi-router-web ufi-router-terminal ufi-router-leds ufi-router-reboot ufi-wpa; do
    install -m 755 "$source/$name" "$r/etc/init.d/$name"
done
for name in usb-gadget helper-sandbox web-sandbox led-sandbox led-runner reboot-queue; do
    install -m 755 "$source/$name" "$r/usr/local/lib/ufi-router/$name"
done
install -m 644 "$source/management.nft" "$r/etc/ufi-router/management.nft"
install -d -m 755 "$r/etc/NetworkManager/dispatcher.d" "$r/etc/avahi"
install -m 755 "$source/90-ufi-wifi-management" "$r/etc/NetworkManager/dispatcher.d/90-ufi-wifi-management"
install -m 644 "$source/avahi-daemon.conf" "$r/etc/avahi/avahi-daemon.conf"
install -m 755 /usr/sbin/msm-firmware-loader.sh "$r/usr/sbin/msm-firmware-loader.sh"
cp -a /lib/modules/6.6.0-msm8916 "$r/lib/modules/"
find /lib/firmware -mindepth 1 -maxdepth 1 ! -name msm-firmware-loader \
    -exec cp -a '{}' "$r/lib/firmware/" \;
mkdir -p "$r/lib/firmware/msm-firmware-loader"
cp -a /etc/NetworkManager/system-connections/ufi-usb.nmconnection \
    /etc/NetworkManager/system-connections/ufi-hotspot.nmconnection \
    /etc/NetworkManager/system-connections/ufi-cellular.nmconnection \
    "$r/etc/NetworkManager/system-connections/"
if [ -f /etc/NetworkManager/system-connections/ufi-client.nmconnection ]; then
    cp -a /etc/NetworkManager/system-connections/ufi-client.nmconnection "$r/etc/NetworkManager/system-connections/"
fi
cp -a /etc/ufi-router/auth.json /etc/ufi-router/ca.crt /etc/ufi-router/tls "$r/etc/ufi-router/"
cp -a /etc/ssh/ssh_host_ed25519_key /etc/ssh/ssh_host_ed25519_key.pub "$r/etc/ssh/"
cp -a /root/.ssh/authorized_keys "$r/root/.ssh/"
chmod 600 "$r/root/.ssh/authorized_keys" "$r/etc/ssh/ssh_host_ed25519_key"
# Keep a usable local root account without copying Debian's shell/database.
awk -F: 'NR==FNR {if ($1=="root") root=$0; next} {if ($1=="root") print root; else print}' \
    /etc/shadow "$r/etc/shadow" > "$r/etc/shadow.new"
chmod 600 "$r/etc/shadow.new"
mv "$r/etc/shadow.new" "$r/etc/shadow"
chroot "$r" /usr/sbin/addgroup -S -g 994 ufi-router
chroot "$r" /usr/sbin/adduser -S -D -H -u 999 -G ufi-router -s /sbin/nologin ufi-router
chroot "$r" /usr/bin/dbus-uuidgen --ensure=/etc/machine-id
mkdir -p "$r/var/lib/dbus"
ln -s /etc/machine-id "$r/var/lib/dbus/machine-id"
chown -R root:994 "$r/etc/ufi-router"
chmod 750 "$r/etc/ufi-router" "$r/etc/ufi-router/tls"
chmod 640 "$r/etc/ufi-router/auth.json" "$r/etc/ufi-router/tls/server.key"
cat > "$r/etc/ssh/sshd_config" <<'EOF'
Port 22
HostKey /etc/ssh/ssh_host_ed25519_key
PermitRootLogin prohibit-password
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
AuthorizedKeysFile .ssh/authorized_keys
AllowUsers root
X11Forwarding no
PermitTunnel no
GatewayPorts no
UseDNS no
Subsystem sftp /usr/lib/ssh/sftp-server
EOF
cat > "$r/etc/NetworkManager/NetworkManager.conf" <<'EOF'
[main]
plugins=keyfile
dns=default
dhcp=internal
no-auto-default=*
[device]
wifi.backend=wpa_supplicant
EOF
printf 'rc_need="dbus ufi-usb-gadget"\nrc_after="rmtfs"\n' > "$r/etc/conf.d/networkmanager"
printf 'rc_need="dbus polkit rmtfs"\n' > "$r/etc/conf.d/modemmanager"
printf 'command_args="-r -P -s"\nrc_need="ufi-firmware udev-settle"\n' > "$r/etc/conf.d/rmtfs"
printf 'rc_need="ufi-management-firewall"\nrc_after="networkmanager"\nsshd_disable_keygen=yes\n' > "$r/etc/conf.d/sshd"
printf 'SYSLOGD_OPTS="-C32 -O /dev/null"\n' > "$r/etc/conf.d/syslog"
printf 'ufi-router\n' > "$r/etc/hostname"
printf '127.0.0.1 localhost ufi-router\n::1 localhost\n' > "$r/etc/hosts"
cat > "$r/etc/fstab" <<'EOF'
# The kernel and early init mount the shared ext4 root and verified ext2 boot.
UUID=11111111-2222-4333-8444-555555555553 /boot ext2 defaults,noatime,nodev,nosuid 0 0
tmpfs /tmp tmpfs mode=1777,nodev,nosuid,size=32m 0 0
tmpfs /var/log tmpfs mode=755,nodev,nosuid,size=4m 0 0
EOF
cat > "$r/etc/inittab" <<'EOF'
::sysinit:/sbin/openrc sysinit
::sysinit:/sbin/openrc boot
::wait:/sbin/openrc default
::ctrlaltdel:/sbin/reboot
::shutdown:/sbin/openrc shutdown
EOF
printf 'https://dl-cdn.alpinelinux.org/alpine/v3.24/main\nhttps://dl-cdn.alpinelinux.org/alpine/v3.24/community\n' > "$r/etc/apk/repositories"
ln -s /run/NetworkManager/resolv.conf "$r/etc/resolv.conf"
mkdir -p "$r/var/lib/misc"
touch "$r/var/lib/misc/openrc-shutdowntime"
# APK post-install defaults are replaced deliberately. No runlevel is executed.
find "$r/etc/runlevels" -mindepth 2 -maxdepth 2 -type l -delete
for svc in devfs procfs sysfs ufi-firmware udev udev-trigger udev-settle; do
    chroot "$r" /sbin/rc-update add "$svc" sysinit
done
for svc in modules hostname swclock sysctl bootmisc localmount loopback seedrng; do
    chroot "$r" /sbin/rc-update add "$svc" boot
done
for svc in syslog ufi-router-leds dbus rmtfs polkit modemmanager ufi-wpa ufi-usb-gadget networkmanager ufi-management-firewall sshd ufi-router-helper ufi-router-terminal ufi-router-web chronyd avahi-daemon; do
    chroot "$r" /sbin/rc-update add "$svc" default
done
for svc in killprocs mount-ro; do
    chroot "$r" /sbin/rc-update add "$svc" shutdown
done
printf '\nrc_parallel="NO"\nrc_logger="NO"\n' >> "$r/etc/rc.conf"
sync
printf 'Inactive Alpine services configured. No boot file or running service changed.\n'
