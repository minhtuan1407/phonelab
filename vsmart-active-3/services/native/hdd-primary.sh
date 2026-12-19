# Sourced by hdd.sh after hdd-overlay.sh. The internal layer can stay
# intact for recovery. Only explicit, matching enrollment enables direct I/O.
PRIMARY_RECEIPT=$R/run/hdd-primary.mount
PRIMARY_MARKER=$MNT/VsmartPool/.immich-primary

primary_config() {
    [ ! -e "$FLAG" ] && [ ! -L "$FLAG" ] &&
    [ -f "$R/config/hdd-no-readahead" ] && [ ! -L "$R/config/hdd-no-readahead" ] &&
    [ -f "$PRIMARY" ] && [ ! -L "$PRIMARY" ] &&
    [ "$("$B" stat -c %u:%a "$PRIMARY")" = 0:600 ] &&
    [ "$("$B" stat -c %s "$PRIMARY")" = 33 ] &&
    "$B" grep -Eq '^[0-9a-f]{32}$' "$PRIMARY"
}

# Check the bind root as well as its source. /proc/mounts alone would
# permit a bind of the whole disk or another directory on the same disk.
primary_mounts() {
    "$B" awk -v m="$MNT" -v u="$UPLOAD" -v want="$1" '
        index($5,m "/")==1 || index($5,u "/")==1 {bad=1}
        $5==m || $5==u {
            if (++n[$5]!=1 || $(NF-2)!="fuseblk" || $(NF-3)!="-") bad=1
            mode=(want=="ro" ? "ro" : "rw")
            if (substr($6,1,3)!=mode "," && $6!=mode) bad=1
            if (substr($NF,1,3)!=mode "," && $NF!=mode) bad=1
            if ($4!=($5==m ? "/" : "/VsmartPool/immich")) bad=1
            src[$5]=$(NF-1); fs[$5]=$3; id[$5]=$1
        }
        END {
            if (bad) exit 1
            if (want=="empty") exit (n[m] || n[u])
            if (!id[m]) exit 1
            if (want=="pair") {
                if (!id[u] || id[u]==id[m] || src[m]!=src[u] || fs[m]!=fs[u]) exit 1
                print src[m],fs[m],id[m],id[u]
            } else {
                if (n[u]) exit 1
                print src[m]
            }
        }' /proc/self/mountinfo
}

# A new USB enumeration may use the same block name and SCSI path.
primary_backing() {
    disk_live && [ "$(cat "$sys/ro")" = 0 ] && [ "$(cat "$sys/$part/ro")" = 0 ] || return 1
    disk_path=$(readlink -f "$sys") || return 1
    at=$disk_path
    while [ -n "$at" ] && [ ! -r "$at/devnum" ]; do at=${at%/*}; done
    [ -n "$at" ] && usbnum=$(cat "$at/devnum") || return 1
    case "$usbnum" in ''|0|*[!0-9]*) return 1 ;; esac
    boot=$(cat /proc/sys/kernel/random/boot_id) && [ -n "$boot" ] || return 1
    device_id="$boot $disk_path $usbnum"
}

primary_device() {
    primary_backing && [ "$(cat "$sys/queue/read_ahead_kb")" = 0 ]
}

primary_library() {
    [ -d "$MNT/VsmartPool" ] && [ ! -L "$MNT/VsmartPool" ] &&
    [ -d "$LOWER" ] && [ ! -L "$LOWER" ] &&
    [ -f "$PRIMARY_MARKER" ] && [ ! -L "$PRIMARY_MARKER" ] &&
    "$B" cmp -s "$PRIMARY" "$PRIMARY_MARKER" && markers "$LOWER"
}

primary_identity() {
    pair=$(primary_mounts pair) || return 1
    dev=${pair%% *}
    numbers=${pair#* }
    primary_device || return 1
    [ "${numbers%% *}" = "$(cat "$sys/$part/dev")" ] || return 1
    current="$device_id ${numbers#* }"
}

primary_ready() {
    primary_config && primary_identity &&
    [ -f "$PRIMARY_RECEIPT" ] && [ ! -L "$PRIMARY_RECEIPT" ] &&
    [ "$(cat "$PRIMARY_RECEIPT")" = "$current" ] &&
    primary_library && markers "$UPLOAD"
}

primary_power() {
    [ ! -e "$HOLD" ] && [ ! -L "$HOLD" ] &&
    sh "$R/bin/boot-power.sh" is-ready && sh "$R/bin/boot-power.sh" power &&
    [ "$(cat /sys/class/dual_role_usb/dual-role-type_c_port0/data_role)" = host ]
}

primary_clean() {
    # Only the known clean NTFS flags qualify. An interrupted probe,
    # unknown result or dirty volume needs an offline inspection.
    meta=$("$B" chroot "$R/rootfs/admin" /usr/bin/ntfsinfo -m "$dev" 2>/dev/null) || return 1
    printf '%s\n' "$meta" | "$B" awk '
        $1=="Volume" && $2=="Flags:" {n++; if (NF!=3 || $3!="0x0000") bad=1}
        END {exit (bad || n!=1)}'
}

mount_primary() {
    primary_ready && { echo "already mounted"; return 0; }
    primary_config && primary_mounts empty && primary_power || return 1
    [ "$(sh "$R/bin/svc.sh" status immich)" = "immich stopped" ] || return 1
    dev=$(find_dev) && disk_live || return 1
    "$B" awk -v d="/dev/block/$disk" 'index($1,d)==1 {exit 1}' /proc/mounts || return 1
    sh "$R/bin/svc.sh" run admin-prep >/dev/null 2>&1 || return 1
    empty_target "$MNT" && empty_target "$UPLOAD" && configure_reads && primary_device || return 1
    enrolled=$device_id
    # Never clear block-level protection. Check the enrollment on a read-only
    # mount first. Do not replay an NTFS journal or retry over a partial mount.
    primary_clean &&
    "$B" chroot "$R/rootfs/admin" /usr/bin/ntfs-3g.probe --readonly "$dev" &&
    "$B" chroot "$R/rootfs/admin" /bin/ntfs-3g "$dev" /mnt/hdd \
        -o ro,noatime,norecover,uid=0,gid=0 || return 1
    [ "$(primary_mounts ro)" = "$dev" ] && primary_device && [ "$device_id" = "$enrolled" ] &&
    primary_library && "$B" umount "$MNT" || return 1
    primary_mounts empty && empty_target "$MNT" && primary_config && primary_power &&
    [ "$(find_dev)" = "$dev" ] && primary_device && [ "$device_id" = "$enrolled" ] || return 1
    "$B" chroot "$R/rootfs/admin" /usr/bin/ntfs-3g.probe --readwrite "$dev" &&
    "$B" chroot "$R/rootfs/admin" /bin/ntfs-3g "$dev" /mnt/hdd \
        -o rw,noatime,norecover,uid=0,gid=0,windows_names || return 1
    [ "$(primary_mounts rw)" = "$dev" ] && primary_device && [ "$device_id" = "$enrolled" ] &&
    primary_library && primary_power && empty_target "$UPLOAD" &&
    "$B" mount -o bind "$LOWER" "$UPLOAD" || return 1
    primary_identity && [ "$device_id" = "$enrolled" ] || return 1
    ( set -C; echo "$current" > "$PRIMARY_RECEIPT.new" ) &&
        mv "$PRIMARY_RECEIPT.new" "$PRIMARY_RECEIPT" && primary_ready || return 1
    echo "mounted $dev"
}

primary_action() {
    case "$1" in
        status)
            if primary_ready; then echo "mounted $dev"
            elif primary_config && primary_mounts empty; then
                dev=$(find_dev) || dev=
                echo "not mounted (${dev:-absent})"
            else echo "not mounted (inspect HDD storage)"; fi ;;
        mode) primary_ready && echo hdd ;;
        check)
            primary_ready || return 1
            inventory | "$B" sh -c 'exec "$@" 3<"$0"' "$UPLOAD" "$B" chroot "$R/rootfs/admin" \
                /usr/bin/python3 -IB /native/bin/immich-overlay.py primary || return 1
            primary_ready ;;
        mount) mount_primary ;;
        umount)
            [ "$(sh "$R/bin/svc.sh" status immich)" = "immich stopped" ] || return 1
            primary_ready && "$B" sync -f "$UPLOAD" && primary_ready &&
                "$B" umount "$UPLOAD" && "$B" umount "$MNT" && echo unmounted ;;
        *) return 1 ;;
    esac
}
