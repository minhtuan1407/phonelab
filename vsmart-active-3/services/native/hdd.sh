#!/system/bin/sh
# Manage the enrolled Immich disks in the admin chroot.
#   hdd.sh mount|umount|status   (managed libraries also have mode and check)
set -u
R=/data/vsmart-native
B=/data/adb/magisk/busybox
UUID=A011B022C033D044
MNT=$R/rootfs/admin/mnt/hdd
UPLOAD=$R/rootfs/immich/usr/src/app/upload
STORE=$R/immich-temporary
FLAG=$R/config/hdd-internal-overlay
PRIMARY=$R/config/hdd-primary
POOL=$R/config/hdd-pool
POOL_RECEIPT=$R/run/hdd-pool.mount
HOLD=$R/config/hdd-maintenance

# Maintenance must not probe an unresponsive device, even after a reboot.
if [ -e "$HOLD" ] || [ -L "$HOLD" ]; then
    case ${1:-status} in
        status) echo "not mounted (maintenance)"; exit 0 ;;
        umount) ;;
        *) echo "HDD held for maintenance"; exit 1 ;;
    esac
fi
find_dev() {
    for d in /dev/block/sd[a-z][0-9]*; do
        [ -b "$d" ] || continue
        [ "$("$B" blkid "$d" 2>/dev/null | "$B" sed -n 's/.*UUID="\([^"]*\)".*/\1/p')" = "$UUID" ] && { echo "$d"; return 0; }
    done
    return 1
}
# Reconnection resets the queue. Opt in only for this disk and only
# before a new mount. Leave the hardware request limit untouched.
configure_reads() (
    [ -f "$R/config/hdd-no-readahead" ] || exit 0
    part=${dev##*/}
    case "$part" in sd[a-z]1) ;; *) exit 1 ;; esac
    # Pin the sysfs directory so device-name reuse cannot redirect a write.
    cd -P "/sys/block/${part%1}" || exit 1
    [ "$(cat size)" = 976773168 ] && [ "$(cat "$part/start")" = 2048 ] || exit 1
    [ "$(find_dev)" = "$dev" ] || exit 1
    read -r ahead < queue/read_ahead_kb || exit 1
    case "$ahead" in 0) exit 0 ;; ''|*[!0-9]*) exit 1 ;; esac
    echo 0 > queue/read_ahead_kb && [ "$(cat queue/read_ahead_kb)" = 0 ]
)
# A partial enrollment or lost configuration must never select NTFS alone.
pool_requested() {
    for path in "$POOL" "$POOL.staged" "$POOL_RECEIPT"; do
        if [ -e "$path" ] || [ -L "$path" ]; then return 0; fi
    done
    return 1
}
# Either half of the opt-in must prevent returning to the old writable
# mount. A missing helper or partial setup always requires inspection.
if [ -e "$STORE" ] || [ -L "$STORE" ] || [ -e "$FLAG" ] || [ -L "$FLAG" ] ||
    [ -e "$PRIMARY" ] || [ -L "$PRIMARY" ] || pool_requested; then
    # shellcheck disable=SC1091
    . "$R/bin/hdd-overlay.sh" || exit 1
    managed_action() {
        if pool_requested; then
            # shellcheck disable=SC1091
            . "$R/bin/hdd-primary.sh" || return 1
            # shellcheck disable=SC1091
            . "$R/bin/hdd-pool.sh" || return 1
            pool_action "$1"
        elif [ -e "$PRIMARY" ] || [ -L "$PRIMARY" ]; then
            # shellcheck disable=SC1091
            . "$R/bin/hdd-primary.sh" || return 1
            primary_action "$1"
        else
            overlay_action "$1"
        fi
    }
    case ${1:-status} in
        mount|umount|probe)
            # Only the waiting parent holds this lock. A background ntfs-3g
            # inheriting the descriptor would block every later unmount.
            exec 9>>"$R/run/hdd-overlay.lock"
            # Android mksh closes fd 9 on exec. Pass a copy to flock only.
            "$B" flock -n 8 8>&9 || exit 1
            (exec 9>&-; managed_action "$1") ;;
        *) managed_action "${1:-status}" ;;
    esac
    exit $?
fi
# A fast USB reconnect can give the same UUID a different block device.
# Read both mount sources. Reject stacked mounts and unexpected filesystems.
source_of() {
    "$B" awk -v path="$1" '$2 == path {
        if (++count > 1 || $3 != "fuseblk") exit 1
        print $1
    }' /proc/mounts
}
main=$(source_of "$MNT") && bind=$(source_of "$UPLOAD") || exit 1
matches() {
    [ -n "$main" ] && [ "$main" = "$dev" ] && { [ -z "$bind" ] || [ "$bind" = "$dev" ]; }
}
clear_gone() {
    # Only detach a vanished disk. A failed UUID probe on a live device
    # or a different upload mount needs inspection, not a forced unmount.
    case "$main" in /dev/block/sd[a-z][0-9]*) ;; *) return 1 ;; esac
    [ ! -e "$main" ] && { [ -z "$bind" ] || [ "$bind" = "$main" ]; } || return 1
    sh "$R/bin/svc.sh" stop immich || return 1
    [ "$(sh "$R/bin/svc.sh" status immich)" = "immich stopped" ] || return 1
    [ ! -e "$main" ] || return 1
    if [ -n "$bind" ]; then "$B" umount "$UPLOAD" || return 1; fi
    "$B" umount "$MNT" || return 1
    echo "cleared stale mount $main"
}
case ${1:-status} in
    mount)
        if [ -n "$main$bind" ]; then
            dev=$(find_dev) || dev=
            matches && { echo "already mounted"; exit 0; }
            clear_gone || { echo "cannot safely clear stale HDD mount"; exit 1; }
        fi
        dev=$(find_dev) || { echo "HDD $UUID not attached"; exit 1; }
        configure_reads || { echo "check HDD identity and read-ahead setting"; exit 1; }
        sh "$R/bin/svc.sh" run admin-prep >/dev/null 2>&1 || true
        mkdir -p "$MNT"
        "$B" chroot "$R/rootfs/admin" /bin/ntfs-3g "$dev" /mnt/hdd -o rw,noatime,uid=0,gid=0,windows_names && echo "mounted $dev" ;;
    umount)
        [ -n "$main" ] || { echo "not mounted"; exit 0; }
        sync; "$B" umount "$MNT" && echo "unmounted" ;;
    status)
        dev=$(find_dev) || dev=
        if matches; then echo "mounted $dev"
        elif [ -n "$main$bind" ]; then echo "stale (drive gone or mount mismatch)"
        else echo "not mounted (${dev:-absent})"; fi ;;
esac
