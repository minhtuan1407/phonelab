# Sourced by hdd.sh only for an explicitly prepared internal overlay.
# The HDD stays block-level read-only. No automatic stale mount cleanup.
LOWER=$MNT/VsmartPool/immich
UPPER=$STORE/upper
WORK=$STORE/work
RECEIPT=$R/run/hdd-overlay.mount
ID=.vsmart-internal-id
umask 077

layout_ready() {
    for p in "$STORE" "$UPPER" "$WORK"; do
        [ -d "$p" ] && [ ! -L "$p" ] || return 1
        [ "$("$B" stat -c %d "$p")" = "$("$B" stat -c %d "$R")" ] || return 1
    done
    [ "$("$B" stat -c %u:%a "$STORE")" = 0:700 ] &&
    [ -f "$FLAG" ] && [ ! -L "$FLAG" ] &&
    [ -f "$UPPER/$ID" ] && [ ! -L "$UPPER/$ID" ] &&
    [ "$("$B" stat -c %s "$FLAG")" = 33 ] &&
    "$B" grep -Eq '^[0-9a-f]{32}$' "$FLAG" &&
    "$B" cmp -s "$FLAG" "$UPPER/$ID" &&
    [ -f "$R/config/hdd-no-readahead" ]
}

# Require both whole mounts at these paths and no nested or stacked mounts.
# Match option tokens, not substrings that can name another upper directory.
mount_pair() {
    "$B" awk -v m="$MNT" -v u="$UPLOAD" -v l="$LOWER" -v a="$UPPER" -v w="$WORK" '
        function option(key, val,    i,n,matches,part) {
            n=split($4, part, ",")
            for(i=1;i<=n;i++) if(index(part[i],key "=")==1) {
                if(part[i]!=key "=" val) return 0
                matches++
            }
            return matches==1
        }
        $2==m {nm++; disk=$1; if($3!="fuseblk" || $4!~/^ro(,|$)/) bad=1}
        $2==u {nu++; if($1!="vsmart-immich" || $3!="overlay" || $4!~/^rw(,|$)/ ||
                    !option("lowerdir",l) || !option("upperdir",a) || !option("workdir",w)) bad=1}
        index($2,m "/")==1 || index($2,u "/")==1 {bad=1}
        END {
            if(bad) exit 1
            if(nm==0 && nu==0) exit 0
            if(nm!=1 || nu!=1) exit 1
            print disk
        }' /proc/mounts
}

# All device and filesystem probes must pass even for manual starts.
disk_live() {
    case "$dev" in /dev/block/sd[a-z]1) part=${dev##*/}; disk=${part%1} ;; *) return 1 ;; esac
    sys=/sys/block/$disk
    [ -b "$dev" ] && [ -b "/dev/block/$disk" ] &&
    [ "$(cat "$sys/size")" = 976773168 ] &&
    [ "$(cat "$sys/$part/start")" = 2048 ] &&
    [ "$(cat "$sys/$part/size")" = 976771087 ] &&
    [ "$(cat "$sys/device/state")" = running ] &&
    [ "$(cat "$sys/device/ioerr_cnt")" = 0x0 ]
}

locked() {
    disk_live && [ "$(cat "$sys/ro")" = 1 ] && [ "$(cat "$sys/$part/ro")" = 1 ] &&
        [ "$(cat "$sys/queue/read_ahead_kb")" = 0 ]
}

# A new device can reuse sda1. Pin both mount IDs and the SCSI path for the
# current boot instead of continually waking this disk with a UUID probe.
identity() {
    disk_path=$(readlink -f "$sys") || return 1
    boot=$(cat /proc/sys/kernel/random/boot_id) || return 1
    ids=$("$B" awk -v m="$MNT" -v u="$UPLOAD" '
        $5==m || $5==u { if($4!="/") bad=1; id[$5]=$1; n++ }
        END {if(bad || n!=2 || !id[m] || !id[u]) exit 1; print id[m],id[u]}
    ' /proc/self/mountinfo) || return 1
    echo "$boot $disk_path $ids"
}

markers() {
    for dir in library upload thumbs encoded-video profile backups; do
        [ -d "$1/$dir" ] && [ ! -L "$1/$dir" ] &&
        [ -f "$1/$dir/.immich" ] && [ ! -L "$1/$dir/.immich" ] || return 1
    done
}

view_ready() {
    layout_ready && dev=$(mount_pair) && locked &&
    current=$(identity) && [ "$(cat "$RECEIPT")" = "$current" ] &&
    "$B" cmp -s "$FLAG" "$UPLOAD/$ID" &&
    markers "$LOWER" && markers "$UPLOAD"
}

# The SQL client never receives a writable transaction. The Python process
# rejects missing END if psql fails or the result stream is interrupted.
inventory() (
    set -e
    # shellcheck disable=SC1091
    . "$R/config/secrets/database.env"
    "$B" chroot "$R/rootfs/postgres" /usr/bin/env -i \
        PATH=/usr/lib/postgresql/14/bin:/usr/bin:/bin \
        PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=15000' \
        psql -X -qAt -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -h /var/run/postgresql -d "$POSTGRES_DB" <<'SQL' || exit 1
WITH active AS (
  SELECT id, "originalPath" FROM asset WHERE "deletedAt" IS NULL AND NOT "isOffline"
)
SELECT 'original', coalesce(e."fileSizeInByte",-1), encode(convert_to(a."originalPath",'UTF8'),'hex')
FROM active a LEFT JOIN asset_exif e ON e."assetId"=a.id
UNION ALL
SELECT 'derived', -1, encode(convert_to(f.path,'UTF8'),'hex')
FROM active a JOIN asset_file f ON f."assetId"=a.id;
SQL
    echo END
)

check_inventory() {
    view_ready || return 1
    inventory | "$B" sh -c 'exec "$@" 3<"$0"' "$UPLOAD" "$B" chroot "$R/rootfs/admin" \
        /usr/bin/python3 -IB /native/bin/immich-overlay.py check || return 1
    view_ready
}

empty_target() {
    [ -d "$1" ] && [ ! -L "$1" ] && files=$(ls -A "$1") && [ -z "$files" ]
}

mount_overlay() {
    view_ready && { echo "already mounted"; return 0; }
    layout_ready && existing=$(mount_pair) && [ -z "$existing" ] || return 1
    [ "$(sh "$R/bin/svc.sh" status immich)" = "immich stopped" ] || return 1
    sh "$R/bin/boot-power.sh" is-ready && sh "$R/bin/boot-power.sh" power || return 1
    [ "$(cat /sys/class/dual_role_usb/dual-role-type_c_port0/data_role)" = host ] || return 1
    dev=$(find_dev) && disk_live || return 1
    "$B" awk -v d="/dev/block/$disk" 'index($1,d)==1 {exit 1}' /proc/mounts || return 1
    sh "$R/bin/svc.sh" run admin-prep >/dev/null 2>&1 || return 1
    empty_target "$MNT" && empty_target "$UPLOAD" && configure_reads || return 1
    "$B" blockdev --setro "$dev" && "$B" blockdev --setro "/dev/block/$disk" || return 1
    locked && [ "$(find_dev)" = "$dev" ] || return 1
    "$B" chroot "$R/rootfs/admin" /usr/bin/ntfs-3g.probe --readonly "$dev" || return 1
    "$B" chroot "$R/rootfs/admin" /bin/ntfs-3g "$dev" /mnt/hdd \
        -o ro,noatime,norecover,uid=0,gid=0 || return 1
    # Leave partial mounts for inspection. Never mount over them or switch
    # the HDD to writable mode as a fallback.
    "$B" grep -q "^$dev $MNT fuseblk ro," /proc/mounts &&
    markers "$LOWER" && locked && [ "$(find_dev)" = "$dev" ] || return 1
    "$B" mount -t overlay -o "lowerdir=$LOWER,upperdir=$UPPER,workdir=$WORK" \
        vsmart-immich "$UPLOAD" || return 1
    [ "$(mount_pair)" = "$dev" ] && locked || return 1
    identity > "$RECEIPT.new" && mv "$RECEIPT.new" "$RECEIPT" || return 1
    view_ready || return 1
    echo "mounted $dev"
}

overlay_action() {
    case "$1" in
        status)
            if view_ready; then echo "mounted $dev"
            elif layout_ready && existing=$(mount_pair) && [ -z "$existing" ]; then
                dev=$(find_dev) || dev=
                echo "not mounted (${dev:-absent})"
            else echo "not mounted (inspect internal storage)"; fi ;;
        mode) view_ready && echo internal ;;
        check) check_inventory ;;
        mount) mount_overlay ;;
        umount)
            [ "$(sh "$R/bin/svc.sh" status immich)" = "immich stopped" ] || return 1
            view_ready && "$B" sync -f "$UPPER" && "$B" umount "$UPLOAD" &&
                "$B" umount "$MNT" && echo unmounted ;;
        *) return 1 ;;
    esac
}
