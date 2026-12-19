#!/bin/sh
# Evaluate actual Alpine udev rules against the known gadget. The test has a
# private network namespace, device tree and udev database, and read-only sysfs.
set -eu
r=/srv/ufi-alpine/root
if [ "${1:-}" != isolated ]; then
    exec unshare --mount --pid --fork --net --uts --mount-proc "$0" isolated
fi
[ "$$" = 1 ]
mount --make-rprivate /
mount --bind "$r" "$r"
mount -t proc proc "$r/proc"
mount --bind /sys "$r/sys"
mount -o remount,bind,ro "$r/sys"
mount -t tmpfs -o mode=755,nosuid tmpfs "$r/dev"
mknod -m666 "$r/dev/null" c 1 3
mknod -m666 "$r/dev/urandom" c 1 9
mount -t tmpfs -o mode=755,nosuid,nodev tmpfs "$r/run"
chroot "$r" /bin/udevadm test --action=add /sys/class/net/usb0 > "$r/run/gadget-policy.txt" 2>&1
grep -E '^(DEVTYPE|NM_UNMANAGED)=' "$r/run/gadget-policy.txt"
grep -q '^DEVTYPE=gadget$' "$r/run/gadget-policy.txt"
grep -q '^NM_UNMANAGED=0$' "$r/run/gadget-policy.txt"
printf 'Actual Alpine udev USB gadget policy permits NetworkManager ownership.\n'
