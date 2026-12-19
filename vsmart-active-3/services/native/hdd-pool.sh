# Sourced by hdd.sh. Only expose the two enrolled Immich directories.
# The existing primary helper manages the NTFS bind at /mnt/first. The
# server gets a separate bind of the checked mergerfs mount.
FIRST=$R/rootfs/admin/mnt/first
EXTRA=$R/rootfs/admin/mnt/extra
MERGED=$R/rootfs/admin/mnt/merged
SECOND_UUID=D0C0-1001
SECOND_LIB=$EXTRA/VsmartPool/immich
MERGERFS_SHA=7a9005dae781267b56a53c91667a9e9b834afe333fb9a3a89614dcae94364aa2

pool_config() {
    primary_config &&
    [ ! -e "$POOL.staged" ] && [ ! -L "$POOL.staged" ] &&
    [ -f "$POOL" ] && [ ! -L "$POOL" ] &&
    [ "$("$B" stat -c %u:%a "$POOL")" = 0:600 ] &&
    [ "$("$B" stat -c %s "$POOL")" = 33 ] &&
    "$B" grep -Eq '^[0-9a-f]{32}$' "$POOL" &&
    [ "$(cat "$POOL")" != "$(cat "$PRIMARY")" ]
}

second_library() {
    marker=$EXTRA/VsmartPool/.immich-secondary
    [ -d "$EXTRA/VsmartPool" ] && [ ! -L "$EXTRA/VsmartPool" ] &&
    [ -d "$SECOND_LIB" ] && [ ! -L "$SECOND_LIB" ] &&
    [ -f "$marker" ] && [ ! -L "$marker" ] &&
    "$B" cmp -s "$POOL" "$marker"
}

# Do not probe the mounted USB devices for a UUID on every status check.
# Match the exact mount IDs, bind roots, SCSI paths and USB enumerations.
pool_mounts() {
    "$B" awk -v x="$EXTRA" -v m="$MERGED" -v u="$UPLOAD" -v want="$1" '
        index($5,x "/")==1 || index($5,m "/")==1 || index($5,u "/")==1 {bad=1}
        $5==x || $5==m || $5==u {
            if (++n[$5]!=1 || $4!="/" || $(NF-3)!="-") bad=1
            mode=(want=="ro" ? "ro" : "rw")
            if (substr($6,1,3)!=mode "," && $6!=mode) bad=1
            if (substr($NF,1,3)!=mode "," && $NF!=mode) bad=1
            if ($5==x) {
                if ($(NF-2)!="fuseblk") bad=1
                disk=$(NF-1)
            } else {
                if ($(NF-2)!="fuse.mergerfs" || $(NF-1)!="vsmart-immich" ||
                    $3!~/^0:[0-9]+$/ || ("," $6 ",")!~/,noexec,/) bad=1
            }
            fs[$5]=$3; id[$5]=$1
        }
        END {
            if (bad) exit 1
            if (want=="empty") exit (n[x] || n[m] || n[u])
            if (!id[x]) exit 1
            if (want=="pair") {
                if (!id[m] || !id[u] || id[m]==id[u] || fs[m]!=fs[u]) exit 1
                print disk,fs[x],id[x],id[m],id[u],fs[m]
            } else {
                if (n[u] || (want=="merged" ? !id[m] : n[m])) exit 1
                print disk,fs[x],id[x]
            }
        }' /proc/self/mountinfo
}

second_device() {
    case "$second" in /dev/block/sd[a-z]1) sp=${second##*/}; sd=${sp%1} ;; *) return 1 ;; esac
    sx=/sys/block/$sd
    [ -b "$second" ] && [ -b "/dev/block/$sd" ] &&
    [ "$(cat "$sx/size")" = 976773168 ] && [ "$(cat "$sx/$sp/start")" = 2048 ] &&
    [ "$(cat "$sx/$sp/size")" = 976771120 ] && [ "$(cat "$sx/ro")" = 0 ] &&
    [ "$(cat "$sx/$sp/ro")" = 0 ] && [ "$(cat "$sx/device/state")" = running ] &&
    [ "$(cat "$sx/device/ioerr_cnt")" = 0x0 ] || return 1
    second_number=$(cat "$sx/$sp/dev") && second_path=$(readlink -f "$sx") || return 1
    here=$second_path
    while [ -n "$here" ] && [ ! -r "$here/devnum" ]; do here=${here%/*}; done
    [ -n "$here" ] && enum=$(cat "$here/devnum") || return 1
    case "$enum" in ''|0|*[!0-9]*) return 1 ;; esac
    second_id="$second_path $enum"
}

queue_limits() {
    [ "$(cat "$1/queue/max_sectors_kb")" = 4 ] &&
    [ "$(cat "$1/queue/nr_requests")" = 4 ] &&
    [ "$(cat "$1/queue/read_ahead_kb")" = 0 ]
}

# A 4 KiB size cap alone allowed 261 pending requests at a disconnect.
# Limit request allocation too. Neither setting bounds all dirty pages.
# Pin sysfs while changing only the two checked, unmounted disks.
configure_queue() (
    cd -P "$1" || exit 1
    [ "$PWD" = "$2" ] && [ "$(cat "$3/dev")" = "$4" ] &&
    [ "$(cat queue/max_hw_sectors_kb)" -ge 4 ] || exit 1
    if [ "$(cat queue/max_sectors_kb)" != 4 ]; then
        echo 4 > queue/max_sectors_kb || exit 1
    fi
    if [ "$(cat queue/nr_requests)" != 4 ]; then
        echo 4 > queue/nr_requests || exit 1
    fi
    if [ "$(cat queue/read_ahead_kb)" != 0 ]; then
        echo 0 > queue/read_ahead_kb || exit 1
    fi
    queue_limits .
)

first_identity() (
    UPLOAD=$FIRST
    primary_identity && queue_limits "$sys" &&
    [ -f "$PRIMARY_RECEIPT" ] && [ ! -L "$PRIMARY_RECEIPT" ] &&
    [ "$current" = "$(cat "$PRIMARY_RECEIPT")" ] && echo "$dev $current"
)

pool_identity() {
    tag=$(first_identity) && pair=$(pool_mounts pair) || return 1
    dev=${tag%% *}
    second=${pair%% *}
    numbers=${pair#* }
    second_device && queue_limits "$sx" && [ "$second" != "$dev" ] &&
    [ "${numbers%% *}" = "$second_number" ] || return 1
    receipt="${tag#* } $second_id ${numbers#* }"
}

pool_matches() {
    pool_config && pool_identity &&
    [ -f "$POOL_RECEIPT" ] && [ ! -L "$POOL_RECEIPT" ] &&
    [ "$(cat "$POOL_RECEIPT")" = "$receipt" ]
}

pool_live() {
    pool_matches &&
    { [ ! -e "$POOL_RECEIPT.failed" ] || [ "$(cat "$POOL_RECEIPT.failed")" != "$receipt" ]; }
}

pool_fault() (
    file=$POOL_RECEIPT.failed
    (set -C; echo "$1" > "$file.$$") && mv "$file.$$" "$file"
    exit 1
)

# The bridge can say "running" and report zero errors throughout a stall.
# Use completed requests, since the pending count and elapsed I/O time
# can increase while the same request is stuck. Never reset USB here.
pool_progress() (
    case "$1" in /dev/block/sd[a-z]1) name=${1##*/}; name=${name%1} ;; *) exit 1 ;; esac
    file=$R/run/hdd-pool.$name.io
    read -r reads rmerge rsize rtime writes wmerge wsize wtime active rest < "/sys/block/$name/stat" || exit 1
    case "$active" in
        0) [ ! -e "$file" ] || rm -f "$file"; exit $? ;;
        ''|*[!0-9]*) exit 1 ;;
    esac
    read -r now rest < /proc/uptime || exit 1
    now=${now%%.*}
    key="$reads $writes $receipt"
    if [ -f "$file" ] && read -r since prev < "$file" && [ "$prev" = "$key" ]; then
        case "$since" in ''|*[!0-9]*) exit 1 ;; esac
        if [ "$since" -gt "$now" ] || [ $((now - since)) -ge 60 ]; then
            # A late completion does not prove that all writes survived.
            pool_fault "$receipt"
            exit 1
        fi
        exit 0
    fi
    tmp=$file.$$
    (set -C; echo "$now $key" > "$tmp") && mv "$tmp" "$file"
)

pool_connected() {
    pool_live && pool_progress "$dev" && pool_progress "$second"
}

# A first read after standby repeatedly reset a USB bridge. Hook 30 requests
# this separately from status, under the same lock as mount and umount.
# Compare completed I/O with the previous poll in Android's root-owned
# tmpfs. Skip active disks and the first sample on a new mount. Rotate
# through 32 offsets to avoid repeatedly reading a cached boot sector.
pool_probe() {
    pool_live || return 1
    expected=$receipt
    for member in "$dev" "$second"; do
        primary_power && pool_live && [ "$expected" = "$receipt" ] || return 1
        diskname=${member##*/}
        read -r reads b c d writes f g h pending rest < "/sys/block/${diskname%1}/stat" || return 1
        file=/dev/.vsmart-pool-${diskname%1}
        prior=''
        [ ! -L "$file" ] || return 1
        if [ -f "$file" ]; then read -r prior < "$file" || prior=''; fi
        sample="$reads $writes $receipt"
        echo "$sample" > "$file" || return 1
        [ "$pending" = 0 ] && [ "$sample" = "$prior" ] || continue
        skip=$(( (reads % 32) * 1024 ))
        if ! "$B" dd if="$member" of=/dev/null bs=4096 count=1 skip="$skip" iflag=direct 2>/dev/null; then
            echo "Direct read failed on $member"
            pool_fault "$expected"
            return 1
        fi
        # Exclude only this read. If other requests arrived during it, the
        # next poll must still see that activity and leave the disk alone.
        read -r after rest < "/sys/block/${diskname%1}/stat" || return 1
        if [ "$after" = "$((reads + 1))" ]; then
            echo "$after $writes $expected" > "$file" || return 1
        fi
    done
}

pool_ready() {
    pool_connected && primary_library && markers "$FIRST" && second_library &&
    markers "$UPLOAD" && pool_live
}

# After a stall, an operator may still drain the exact, fully idle mount.
# Keep all error-count and identity checks. Never force an unmount.
pool_quiet() {
    pool_matches || return 1
    member=${dev##*/}
    "$B" awk 'NF >= 9 && $9 == 0 {n++} END {exit (NR!=2 || n!=2)}' \
        "/sys/block/${member%1}/stat" "$sx/stat" &&
    primary_library && markers "$FIRST" && second_library && markers "$UPLOAD" &&
    pool_matches
}

pool_empty() {
    pool_mounts empty && (UPLOAD=$FIRST; primary_mounts empty)
}

# The watcher can run during a scan. Inspect sysfs only in status, so a
# stalled USB transfer never queues a second blocking filesystem probe.
pool_devices() {
    dev=''
    second=''
    for p in /dev/block/sd[a-z]1; do
        [ -b "$p" ] || continue
        name=${p##*/}
        size=$(cat "/sys/block/${name%1}/$name/size") || return 1
        case "$size" in
            976771087) [ -z "$dev" ] || return 1; dev=$p ;;
            976771120) [ -z "$second" ] || return 1; second=$p ;;
        esac
    done
    primary_backing && second_device || return 1
    scan_id="$device_id $second_id"
    if [ -e "$POOL_RECEIPT.scan-failed" ]; then
        [ "$(cat "$POOL_RECEIPT.scan-failed")" != "$scan_id" ] || return 1
    fi
    "$B" awk -v d="/dev/block/$disk" -v s="/dev/block/$sd" '
        index($1,d)==1 || index($1,s)==1 {exit 1}' /proc/mounts
}

pool_candidates() {
    pool_devices &&
    [ "$(find_dev)" = "$dev" ] &&
    "$B" blkid "$second" | "$B" grep -Eq "(^| )UUID=\"$SECOND_UUID\".* TYPE=\"exfat\""
}

second_clean() {
    # fsck.exfat -n can report clean even with the dirty bit set.
    # Both VolumeFlags bytes must match this enrolled, clean volume.
    flags=$("$B" od -An -tx1 -N2 -j106 "$second") &&
    [ "$("$B" echo "$flags" | "$B" tr -d ' ')" = 0000 ]
}

second_mount() {
    "$B" chroot "$R/rootfs/admin" /usr/sbin/mount.exfat-fuse \
        -o "$1,noatime,nodev,nosuid,noexec,uid=0,gid=0,umask=0077" "$second" /mnt/extra || return 1
    second_device && queue_limits "$sx" && [ "$second_id" = "$enrolled_second" ] &&
    row=$(pool_mounts "$1") && [ "${row% *}" = "$second $second_number" ] &&
    second_library
}

pool_mount() {
    pool_ready && { echo "already mounted"; return 0; }
    pool_config && pool_empty && primary_power &&
    [ "$(sh "$R/bin/svc.sh" status immich)" = "immich stopped" ] || return 1
    sh "$R/bin/svc.sh" run admin-prep >/dev/null 2>&1 || return 1
    for p in "$MNT" "$FIRST" "$EXTRA" "$MERGED" "$UPLOAD"; do empty_target "$p" || return 1; done
    digest=$("$B" sha256sum "$R/rootfs/admin/usr/local/bin/mergerfs") || return 1
    [ "${digest%% *}" = "$MERGERFS_SHA" ] && pool_candidates && primary_backing || return 1
    enrolled_first=$device_id
    enrolled_second=$second_id
    first_number=$(cat "$sys/$part/dev") || return 1
    configure_queue "$sys" "$disk_path" "$part" "$first_number" &&
    second_device && [ "$second_id" = "$enrolled_second" ] &&
    configure_queue "$sx" "$second_path" "$sp" "$second_number" &&
    pool_candidates && primary_device && [ "$device_id" = "$enrolled_first" ] &&
    [ "$second_id" = "$enrolled_second" ] && queue_limits "$sys" && queue_limits "$sx" || return 1
    # A clean NTFS volume flag alone missed an allocation mismatch after a USB stall.
    # Do not send a second scan to a failing pair at every watcher poll.
    if ! { "$B" chroot "$R/rootfs/admin" /usr/sbin/ntfsresize \
            --info --no-action --no-progress-bar "$dev" >/dev/null &&
        second_clean && "$B" chroot "$R/rootfs/admin" /usr/sbin/fsck.exfat -n "$second" >/dev/null &&
        "$B" chroot "$R/rootfs/admin" /usr/bin/python3 -IB /native/bin/exfat-verify.py "$second"; }; then
        (set -C; echo "$scan_id" > "$POOL_RECEIPT.scan-failed.$$") &&
        mv "$POOL_RECEIPT.scan-failed.$$" "$POOL_RECEIPT.scan-failed"
        echo "Storage check failed. Inspect both volumes before retrying." >&2
        return 1
    fi
    pool_candidates && primary_device && [ "$device_id" = "$enrolled_first" ] &&
    [ "$second_id" = "$enrolled_second" ] && queue_limits "$sys" && queue_limits "$sx" && primary_power &&
    second_mount ro && "$B" umount "$EXTRA" || return 1
    pool_empty && pool_config && pool_candidates && primary_device &&
    [ "$device_id" = "$enrolled_first" ] && [ "$second_id" = "$enrolled_second" ] &&
    primary_power && empty_target "$EXTRA" || return 1
    (UPLOAD=$FIRST; mount_primary >/dev/null) || return 1
    first=$(first_identity) && primary_device && [ "$device_id" = "$enrolled_first" ] &&
    second_device && [ "$second_id" = "$enrolled_second" ] &&
    primary_power && pool_mounts empty && second_clean && second_mount rw || return 1
    second_row=$row
    empty_target "$MERGED" && empty_target "$UPLOAD" && pool_config &&
    "$B" chroot "$R/rootfs/admin" /usr/local/bin/mergerfs \
        -o 'fsname=vsmart-immich,category.create=mfs,category.search=ff,func.unlink=ff,func.truncate=ff,minfreespace=8G,statfs=base,cache.files=off,dropcacheonclose=true,threads=2,allow_other,default_permissions,nosuid,nodev,noexec' \
        /mnt/first=RW:/mnt/extra/VsmartPool/immich=RW /mnt/merged || return 1
    [ "$(pool_mounts merged)" = "$second_row" ] && [ "$(first_identity)" = "$first" ] &&
    second_device && [ "$second_id" = "$enrolled_second" ] && second_library &&
    primary_power && markers "$MERGED" && empty_target "$UPLOAD" &&
    "$B" mount -o bind "$MERGED" "$UPLOAD" || return 1
    pool_identity && [ "$tag" = "$first" ] && [ "$second_id" = "$enrolled_second" ] &&
    (set -C; echo "$receipt" > "$POOL_RECEIPT.new") &&
    mv "$POOL_RECEIPT.new" "$POOL_RECEIPT" && pool_ready || return 1
    echo "mounted $dev"
}

pool_action() {
    case "$1" in
        status)
            if pool_connected; then echo "mounted $dev"
            elif pool_config && pool_empty && pool_devices; then
                echo "not mounted ($dev)"
            else echo "not mounted (inspect storage pool)"; fi ;;
        mode) pool_ready && echo pool ;;
        probe) pool_probe ;;
        check)
            pool_ready || return 1
            inventory | "$B" sh -c 'exec "$@" 3<"$0"' "$UPLOAD" "$B" chroot "$R/rootfs/admin" \
                /usr/bin/python3 -IB /native/bin/immich-overlay.py pool || return 1
            pool_ready ;;
        mount) pool_mount ;;
        umount)
            [ "$(sh "$R/bin/svc.sh" status immich)" = "immich stopped" ] || return 1
            pool_quiet && "$B" sync -f "$UPLOAD" && "$B" sync -f "$EXTRA" &&
            "$B" sync -f "$MNT" && pool_quiet && "$B" umount "$UPLOAD" &&
            "$B" umount "$MERGED" && "$B" umount "$EXTRA" &&
            "$B" umount "$FIRST" && "$B" umount "$MNT" && pool_empty && echo unmounted ;;
        *) return 1 ;;
    esac
}
