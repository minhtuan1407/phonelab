#!/bin/sh
# Offline installation only. No live hardware, D-Bus, network or boot mounts
# are exposed to package scripts. Unshare first, before any mount operation.
set -eu
root=/srv/ufi-alpine/root
packages=/srv/ufi-alpine/packages
[ "$(id -u)" = 0 ]
if [ "${1:-}" != isolated ]; then
    exec unshare --mount --pid --fork --net --mount-proc "$0" isolated
fi
[ "$$" = 1 ]
mount --make-rprivate /
[ ! -L "$root" ]
[ "$(cat "$root/etc/alpine-release")" = 3.24.4 ]
[ -d "$packages" ]
mkdir -p "$root/dev" "$root/proc" "$root/sys" "$root/run" "$root/tmp" "$root/packages"
mount -t tmpfs -o mode=755,nosuid tmpfs "$root/dev"
for pair in 'null 1 3' 'zero 1 5' 'random 1 8' 'urandom 1 9'; do
    set -- $pair
    mknod -m 666 "$root/dev/$1" c "$2" "$3"
done
mount -t proc -o nosuid,nodev,noexec proc "$root/proc"
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs "$root/sys"
mount -t tmpfs -o mode=755,nosuid,nodev tmpfs "$root/run"
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs "$root/tmp"
mount --bind "$packages" "$root/packages"
mount -o remount,bind,ro "$root/packages"
chroot "$root" /bin/sh -eu -c '
    /sbin/apk add --no-network --repositories-file /dev/null /packages/*.apk
    /sbin/apk --no-network audit --system >/tmp/apk-audit.txt
    /sbin/apk info | wc -l
'
