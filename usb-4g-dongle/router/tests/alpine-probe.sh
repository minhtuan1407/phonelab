#!/bin/sh
# Read-only Go probe against the existing controller and Wi-Fi driver. Keep
# the real network namespace only for observation. No services are started.
set -eu
r=/srv/ufi-alpine/root
if [ "${1:-}" != isolated ]; then
    exec unshare --mount --pid --fork --mount-proc "$0" isolated
fi
[ "$$" = 1 ]
mount --make-rprivate /
mount --bind "$r" "$r"
mount -t tmpfs -o mode=755,nosuid tmpfs "$r/dev"
for pair in 'null 1 3' 'zero 1 5' 'random 1 8' 'urandom 1 9'; do
    set -- $pair
    mknod -m 666 "$r/dev/$1" c "$2" "$3"
done
mount -t proc proc "$r/proc"
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs "$r/sys"
mount -t tmpfs -o mode=755,nosuid,nodev tmpfs "$r/run"
mkdir -p "$r/run/dbus"
mount --bind /run/dbus "$r/run/dbus"
mount -o remount,bind,ro "$r/run/dbus"
chroot "$r" /usr/local/lib/ufi-router/routerd probe
