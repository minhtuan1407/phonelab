#!/system/bin/sh
# Sourced by immich343-boot.sh, never a standalone service or repair tool.
# The controller calls these functions with errexit outside conditionals.
# V, R and A are Android paths. D is the same release in the admin chroot.
admin(){
 "$B" env -i PATH=/usr/sbin:/sbin:/usr/bin:/bin HOME=/root LANG=C LC_ALL=C "$B" chroot "$A" "$@"
}
ismnt(){ awk -v p="$1" '$5==p{y=1}END{exit !y}' /proc/1/mountinfo; }
hostprep(){
 case "$1" in db|queue|app|edge) rt="$R/root/$1";; *) exit 38;; esac
 test "$(readlink -f "$rt")" = "$rt" && test -f "$rt/usr/bin/setpriv" || exit 39
 if ! ismnt "$rt/proc"; then
   "$B" mount -o bind /proc "$rt/proc"
   "$B" mount -o remount,bind,ro,nosuid,nodev,noexec "$rt/proc"
 fi
 for f in null zero random urandom full; do
   if ! ismnt "$rt/dev/$f"; then "$B" mount -o bind "/dev/$f" "$rt/dev/$f";fi
 done
 if ! ismnt "$rt/dev/shm"; then "$B" mount -t tmpfs -o size=128m,mode=1777,nosuid,nodev,noexec tmpfs "$rt/dev/shm"; fi
 for k in proc dev/shm dev/null dev/urandom;do ismnt "$rt/$k" || exit 34;done
 echo "private mounts ready $1"
}

edge343(){
 "$B" env -i HOME=/work PATH=/bin:/usr/bin XDG_DATA_HOME=/work/data XDG_CONFIG_HOME=/work/config LANG=C.UTF-8 GODEBUG=netdns=go GOMAXPROCS=2 GOMEMLIMIT=136MiB TMPDIR=/tmp "$B" chroot "$R/root/edge" /usr/bin/setpriv --reuid=57043 --regid=57043 --groups=3003 --no-new-privs --bounding-set=-all --inh-caps=-all --ambient-caps=-all /bin/caddy "$@"
}

guest343(){
 role=$1;shift
 case "$role" in
  db) iu=57040;who=postgres;path=/usr/lib/postgresql/14/bin:/usr/local/bin:/usr/bin:/bin ;;
  queue) iu=57041;who=valkey;path=/usr/local/bin:/usr/bin:/bin ;;
  app) iu=57042;who=immichsvc;path=/usr/local/bin:/usr/bin:/bin:/usr/src/app/server/bin ;;
  *) exit 86;;
 esac
 localdir="$R/root/$role"
 test -f "$localdir/usr/bin/setpriv" || exit 92
 "$B" env -i PATH="$path" HOME=/work LANG=C.UTF-8 TZ=Asia/Ho_Chi_Minh USER="$who" LOGNAME="$who" "$B" chroot "$localdir" /usr/bin/setpriv --reuid="$iu" --regid="$iu" --groups=3003 --no-new-privs --bounding-set=-all --inh-caps=-all --ambient-caps=-all "$@"
}
pg343(){
 guest343 db /usr/bin/env LANG=en_US.utf8 PGDATA=/var/lib/postgresql/data PGHOST=/run/postgresql PGPORT=15434 PGUSER=postgres PGDATABASE=postgres LD_PRELOAD=/usr/local/lib/libsysvshm.so "$@"
}

preflight() {
    verify_app_build
    test "$(stat -c %d:%i "$A$D")" = "$(stat -c %d:%i "$R")"
    test -c /dev/fuse && test -c "$A/dev/fuse" || exit 34
    test -f "$A/native/bin/immich343-check.py"
    test -d data/backup-state && test -x bin/mergerfs || exit 35
    test -f root/edge/etc/caddy/direct05.Caddyfile
    # A trusted operator must pin the reviewed local proxy configuration.
    test -f private/direct05.sha256 && test ! -L private/direct05.sha256 || exit 34
    test "$(stat -c '%u:%a' private/direct05.sha256)" = 0:600
    expected_caddy=$(cat private/direct05.sha256)
    case "$expected_caddy" in ''|*[!0-9a-f]*) exit 34 ;; esac
    test "${#expected_caddy}" = 64
    test "$(sha256sum root/edge/etc/caddy/direct05.Caddyfile | cut -d' ' -f1)" = "$expected_caddy"
    test "$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)" -le 443
    grep -qF -- '--host-record=photo.lab.example.org,192.168.50.55,60' "$V/specs/pihole.conf"
    test "$(cat root/db/var/lib/postgresql/data/PG_VERSION)" = 14
    test -s root/app/config/db.secret && test -s root/app/config/valkey.secret && test -s root/queue/work/auth || exit 36
    test "$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)" -gt 2200
    for old in immich postgres valkey camera-photo camera; do
        test "$(sh "$V/bin/svc.sh" status "$old")" = "$old stopped"
    done
    for service in pihole admin-sshd; do
        sh "$V/bin/svc.sh" status "$service" | grep -q ' running'
    done
    processes=$(ps -A -o UID,PID)
    printf '%s\n' "$processes" | "$B" awk 'NR>1 && $1>=57040 && $1<=57043 {n++} END{exit (NR<2 || n!=0)}'
    "$B" awk '$4=="0A" && $2~/:(3C4A|4000|2FFB|01BB|08EB|08EC|9971)$/ {n++} END{exit n!=0}' /proc/net/tcp /proc/net/tcp6
    firewall_base
    "$B" awk '$3~/^8:/ || / - fuseblk / || / - fuse.mergerfs / || / \/dev\/block\/(sd|vold\/public)/ {n++}
        END{exit n!=0}' /proc/1/mountinfo
    for m in data/Blue data/Black data/Pool root/app/usr/src/app/upload; do
        test -d "$m" && test ! -L "$m" && test "$(stat -c %u "$m")" = 0 || exit 37
        contents=$("$B" ls -A "$m")
        test -z "$contents"
    done
    identify
}

# Enclosure order changes after some boots. Pin model, geometry, kernel
# instance, volume serial and a separate marker within the Immich directory.
identify() {
    blue= black=
    for entry in /sys/block/sd?; do
        test -e "$entry/device/model"
        disk=${entry##*/}
        case "$(tr -d ' ' < "$entry/device/model")" in
            00LPLX-60ZNTT1) test -z "$black"; black=$disk ;;
            00LPVX-75V0TT0) test -z "$blue"; blue=$disk ;;
            *) exit 55 ;;
        esac
    done
    test -n "$black" && test -n "$blue" && test "$blue" != "$black" || exit 56
    blue_id=$(instance "$blue")
    black_id=$(instance "$black")
    member Blue
    member Black
}

instance() {
    readlink -f "/sys/block/$1" &&
    "$B" stat -Lc '%d:%i' "/sys/block/$1" "/dev/block/${1}1"
}

member() {
    case "$1" in
        Blue) disk=$blue; expected_id=$blue_id; sectors=976771120; model=00LPVX-75V0TT0; marker=.pool-blue.id ;;
        Black) disk=$black; expected_id=$black_id; sectors=976771087; model=00LPLX-60ZNTT1; marker=.pool-black.id ;;
        *) exit 57 ;;
    esac
    whole=/dev/block/$disk
    part=${whole}1
    sys=/sys/block/$disk
    test -b "$part" && test -b "$whole" || exit 58
    actual_id=$(instance "$disk")
    test -n "$expected_id" && test "$actual_id" = "$expected_id" || exit 59
    test "$(cat "$sys/size")" = 976773168
    test "$(cat "$sys/${disk}1/size")" = "$sectors"
    test "$(tr -d ' ' < "$sys/device/model")" = "$model"
    test "$(cat "$sys/device/state")" = running
    test "$(cat "$sys/device/ioerr_cnt")" = 0x0
    test -s "private/$1.pool.sha256"
    serial=$(cat "private/$1.ntfs")
    case "$serial" in ''|*[!0-9A-F]*) exit 60;; esac
    test "${#serial}" = 16
}
unmounted() {
    "$B" awk -v d="$part" -v m="$R/data/$1" '$1==d||$2==m{n++}END{exit n!=0}' /proc/mounts
    devno=$(cat "$sys/${disk}1/dev")
    "$B" awk -v d="$devno" '$3==d{n++} END{exit n!=0}' /proc/1/mountinfo
}
mounted_as() {
    "$B" awk -v p="$R/data/$1" -v d="$part" -v mode="$2" '
        $2==p {seen++; if($1==d && $3=="fuseblk" && index($4,mode ",")==1)n++}
        END{exit !(seen==1 && n==1)}' /proc/mounts
}
readonly_member() {
    member "$1"
    test "$("$B" blockdev --getro "$part")" = 1
    test "$("$B" blockdev --getro "$whole")" = 1
}
protect() {
    member "$1"
    unmounted "$1"
    "$B" blockdev --setro "$part"
    "$B" blockdev --setro "$whole"
    readonly_member "$1"
}
storage_check() {
    admin /usr/bin/python3 -IB /native/bin/immich343-check.py "$@"
}
flags() {
    meta=$(admin /usr/bin/ntfsinfo -m "$part" 2>>"logs/mount-$boot.log")
    printf '%s\n' "$meta" | "$B" awk '$1=="Volume" && $2=="Flags:" {n++;if(NF!=3 || $3!="0x0000") bad=1}
        END{exit (bad || n!=1)}'
}
proof() {
    root="$R/data/$1/Immich"
    mark="$root/$marker"
    test -d "$root" && test ! -L "$root" || exit 61
    test -f "$mark" && test ! -L "$mark" && test -s "$mark" || exit 62
    test "$(sha256sum <"$mark" | cut -d' ' -f1)" = "$(cat "private/$1.pool.sha256")"
    for folder in upload library encoded-video backups thumbs profile; do
        test -d "$root/$folder" && test ! -L "$root/$folder" || exit 63
        if test -e "$root/$folder/.immich" || test -L "$root/$folder/.immich"; then
            test -f "$root/$folder/.immich" && test ! -L "$root/$folder/.immich" &&
                test -s "$root/$folder/.immich" || exit 64
        fi
    done
}

audit_ro() {
    readonly_member "$1"
    unmounted "$1"
    storage_check volume "$part" "$serial"
    flags
    # The flag and mirror both passed on 18 December despite a corrupt bitmap.
    audit="logs/ro-$1-$boot.log"
    test ! -e "$audit"
    admin /usr/bin/ntfsfix --no-action "$part" >"$audit" 2>&1
    admin /usr/sbin/ntfsresize --info --no-progress-bar "$part" >>"$audit" 2>&1
    grep -q 'Accounting clusters' "$audit"
    grep -q 'Space in use' "$audit"
    if grep -Ei 'dirty|corrupt|mismatch|fail|ERROR|inconsistent' "$audit" >/dev/null; then
        exit 65
    else
        test "$?" = 1
    fi
    ready
    readonly_member "$1"
    unmounted "$1"
    admin /usr/bin/ntfs-3g.probe --readonly "$part"
    admin /bin/ntfs-3g "$part" "$D/data/$1" -o ro,norecover,noatime,nosuid,noexec,nodev,allow_other,uid=0,gid=0 >>"logs/mount-$boot.log" 2>&1
    mounted_as "$1" ro
    proof "$1"
    readonly_member "$1"
}
close_ro() {
    readonly_member "$1"
    mounted_as "$1" ro
    "$B" umount "$R/data/$1"
    unmounted "$1"
}

activate() {
    readonly_member "$1"
    unmounted "$1"
    storage_check volume "$part" "$serial"
    flags
    ready
    readonly_member "$1"
    "$B" blockdev --setrw "$whole"
    "$B" blockdev --setrw "$part"
    member "$1"
    storage_check volume "$part" "$serial"
    admin /bin/ntfs-3g "$part" "$D/data/$1" -o rw,norecover,noatime,nosuid,nodev,noexec,allow_other,uid=57042,gid=57042,fmask=0177,dmask=0077,big_writes >>"logs/mount-$boot.log" 2>&1
    mounted_as "$1" rw
    proof "$1"
    member "$1"
}

firewall_base() {
    iptables -w 4 -C INPUT -j VSMART_SERVER
    iptables -w 4 -C VSMART_SERVER -s 192.168.50.0/24 -j RETURN
    iptables -w 4 -C VSMART_SERVER -p tcp --dport 443 -j DROP
    iptables -w 4 -C VSMART_SERVER -p tcp --dport 2283 -j DROP
    iptables -w 4 -C VSMART_SERVER -d 10.77.0.12/32 -i tun+ -m conntrack --ctdir ORIGINAL -g VSMART_ALGO
    iptables -w 4 -C VSMART_ALGO -j DROP
}
# Add only absent rules. An iptables invocation error must not grant access.
ensure_rule() {
    family=$1
    shift
    if "$family" -w 5 -C "$@" 2>/dev/null; then return 0; else rc=$?; fi
    test "$rc" = 1
    "$family" -w 5 -I "$@"
}
verify_rules() {
    firewall_base
    for family in iptables ip6tables; do
        "$family" -w 5 -C OUTPUT -m owner --uid-owner 57042 ! -o lo -j REJECT
    done
    for port in 2283 2284; do
        iptables -w 5 -C VSMART_ALGO -s 10.77.0.1/32 -d 10.77.0.12/32 -i tun+ -p tcp --dport "$port" -j RETURN
    done
    iptables -w 5 -C VSMART_SERVER -p tcp --dport 2284 -j DROP
    iptables -w 5 -C OUTPUT -o lo -d 127.0.0.1 -p tcp --dport 12283 -m owner ! --uid-owner 0 -j REJECT
    iptables -w 5 -C OUTPUT -o lo -d 127.0.0.1 -p tcp --dport 12283 -m owner --uid-owner 57043 -j ACCEPT
}

install_rules() {
    firewall_base
    for family in iptables ip6tables; do
        ensure_rule "$family" OUTPUT -m owner --uid-owner 57042 ! -o lo -j REJECT
    done
    ensure_rule iptables OUTPUT -o lo -d 127.0.0.1 -p tcp --dport 12283 -m owner ! --uid-owner 0 -j REJECT
    ensure_rule iptables OUTPUT -o lo -d 127.0.0.1 -p tcp --dport 12283 -m owner --uid-owner 57043 -j ACCEPT
    # Rules must follow the jump to the VPN policy. Do not insert a
    # blanket DROP before that jump, or the OCI certificate route fails.
    for port in 2284 8443; do
        if iptables -w 5 -C VSMART_SERVER -p tcp --dport "$port" -j DROP 2>/dev/null; then
            continue
        else
            test "$?" = 1
        fi
        iptables -w 5 -A VSMART_SERVER -p tcp --dport "$port" -j DROP
    done
    for port in 2283 2284; do
        ensure_rule iptables VSMART_ALGO -s 10.77.0.1/32 -d 10.77.0.12/32 -i tun+ -p tcp --dport "$port" -j RETURN
    done
    verify_rules
}
prepare_private() {
    install_rules
    for role in db queue app edge; do
        hostprep "$role"
        awk -v d="$R/root/$role/proc" '$2==d&&$4~/^ro,/ {n++} END{exit n!=1}' /proc/mounts
    done
    edge343 validate --config /etc/caddy/direct05.Caddyfile --adapter caddyfile >"logs/config-$boot.log" 2>&1
}

check_queue() {
    # Valkey 9.1.2's multipart checker only detects REDIS preambles. Use
    # the RDB checker for the snapshot and the AOF checker for each log.
    # The manifest reader returns only validated, single-component names.
    parts=$(storage_check queue "$D/root/queue/data/appendonlydir")
    test -n "$parts" || exit 78
    for part_name in $parts; do
        case "$part_name" in
            *.base.rdb)
                size=$(stat -c %s "root/queue/data/appendonlydir/$part_name")
                report=$(guest343 queue /usr/local/bin/valkey-check-rdb "/data/appendonlydir/$part_name")
                # Reject disabled checksums and any bytes beyond the RDB.
                printf '%s\n' "$report" | grep -Fxq "[offset $size] Checksum OK"
                echo 'Snapshot checksum and length verified' ;;
            *.incr.aof)
                guest343 queue /usr/local/bin/valkey-check-aof "/data/appendonlydir/$part_name" ;;
            *) exit 78 ;;
        esac
    done
}

recover_local() {
    # Never initialize, repair, truncate or discard a stale database lock.
    # PG14 handles normal WAL recovery and a stale PID file itself.
    test -s root/queue/data/appendonlydir/appendonly.aof.manifest
    grep -q '^appendonly yes$' root/queue/work/photos.conf
    grep -q '^bind 127.0.0.1$' root/queue/work/photos.conf
    check_queue >"logs/aof-$boot.log" 2>&1
    control=$(pg343 pg_controldata /var/lib/postgresql/data)
    dbstate=$(printf '%s\n' "$control" | sed -n 's/^Database cluster state: *//p')
    case "$dbstate" in
        "shut down"|"in production") ;;
        *) exit 78 ;;
    esac
    ready
    pg343 pg_ctl -D /var/lib/postgresql/data -w -t 45 -l /work/pg.log start
    test "$(pg343 psql -X -v ON_ERROR_STOP=1 -qAt -d livephoto -c 'SELECT current_database()')" = livephoto || exit 79
    guest343 queue /usr/local/bin/valkey-server /work/photos.conf --daemonize yes --aof-load-truncated no >"logs/queue-$boot.log" 2>&1
    waitqueue(){
     guest343 queue /bin/sh -eu -c 'export VALKEYCLI_AUTH=$(cat /work/auth); valkey-cli -h 127.0.0.1 -p 16384 PING' 2>>"logs/queue-$boot.log" |grep -q '^PONG'
    }
    i=0
    until waitqueue;do
     i=$((i+1));test "$i" -lt 45 || exit 80
     "$B" sleep 1
    done
}
catalog() {
    for drive in Blue Black; do
        readonly_member "$drive"
        mounted_as "$drive" ro
        proof "$drive"
    done
    for folder in upload library encoded-video backups thumbs profile; do
        test -s "data/Blue/Immich/$folder/.immich" ||
            test -s "data/Black/Immich/$folder/.immich"
    done
    # Stream only path and length. No private catalog is written to disk.
    # The mandatory terminator prevents partial query results from passing.
    {
        pg343 psql -XqAt -v ON_ERROR_STOP=1 -d livephoto <<'SQL' || exit 79
BEGIN READ ONLY;
SELECT coalesce(e."fileSizeInByte",-1),encode(convert_to(a."originalPath",'UTF8'),'hex')
FROM asset AS a LEFT JOIN asset_exif AS e ON e."assetId"=a.id;
COMMIT;
SQL
        echo END
    } | storage_check catalog "$D/data"
    for drive in Blue Black; do readonly_member "$drive"; done
}

merge_pool() {
    for drive in Blue Black; do
        member "$drive"
        mounted_as "$drive" rw
        proof "$drive"
    done
    admin /bin/sh -eu -c '
     cd "$1"
     export PATH="$PWD/bin:$PATH"
     "$PWD/bin/mergerfs" -o rw,noatime,nosuid,nodev,noexec,allow_other,cache.files=partial,category.create=mfs,category.search=ff,minfreespace=8G,statfs=base,fsname=Immich,threads=2 "$PWD/data/Blue/Immich:$PWD/data/Black/Immich" "$PWD/data/Pool"
    ' admin "$D" >>"logs/mount-$boot.log" 2>&1
    target="$R/root/app/usr/src/app/upload"
    pool="$R/data/Pool"
    awk -v dst="$pool" '$5==dst && $0~/ - fuse.mergerfs Immich / {n++}END{exit n!=1}' /proc/1/mountinfo
    storage_check capacity "$D/data/Pool"
    ismnt "$target" && exit 70
    "$B" mount -o bind "$pool" "$target"
    ismnt "$target" || exit 71
    test -d "$target/backups/yucca" && test ! -L "$target/backups/yucca" || exit 72
    ismnt "$target/backups/yucca" && exit 72
    "$B" mount -o bind "$R/data/backup-state" "$target/backups/yucca"
}
prove_pool() {
    verify_rules
     for drive in Blue Black;do
      member "$drive"
      awk -v p="$R/data/$drive" -v d="$part" '$1==d&&$2==p&&$3=="fuseblk"&&$4~/^rw,/ {n++}END{exit n!=1}' /proc/mounts || exit 73
      test "$(sha256sum <"$target/$marker" | cut -d' ' -f1)" = "$(cat "private/$drive.pool.sha256")" || exit 74
     done
     for p in "$target" "$pool";do
      awk -v q="$p" '$1=="Immich"&&$2==q&&$3=="fuse.mergerfs"&&$4~/^rw,/ {n++}END{exit n!=1}' /proc/mounts || exit 75
     done
     test "$(stat -c %d:%i "$R/data/backup-state")" = "$(stat -c %d:%i "$target/backups/yucca")" || exit 76
     guest343 app /bin/sh -ec 'cd /usr/src/app/upload;for f in library upload thumbs encoded-video backups profile;do test -s "$f/.immich" && test -r "$f/.immich" || exit 77;done'
}

# This check reads only internal storage. A release mix-up must stop before
# an older worker can request the complete packet index again.
verify_app_build() {
    app_pin=private/app401.sha256
    app_module=root/app/usr/src/app/server/dist/services/metadata.service.js
    test -f "$app_pin" && test ! -L "$app_pin" || exit 107
    test -f "$app_module" && test ! -L "$app_module" || exit 107
    app_package=root/app/usr/src/app/server/package.json
    test -f "$app_package" && test ! -L "$app_package" || exit 107
    admin /usr/bin/python3 -IB -c '
import json, sys
package = json.load(sys.stdin)
sys.exit(0 if package.get("name") == "immich" and package.get("version") == "4.0.1" else 1)
' <"$app_package" || exit 107
    expected_module=$(cat "$app_pin")
    test "${#expected_module}" = 64 || exit 107
    actual_module=$(sha256sum "$app_module")
    test "${actual_module%% *}" = "$expected_module" || exit 107
}

# The first v4 start can rebuild the location index after the API answers.
# Only a supervised migration gets a longer wait. Boot and USB recovery
# keep their previous limit. Both workers must report ready in either case.
app_attempts() {
    case "${1:-}" in migration) echo 300 ;; *) echo 75 ;; esac
}

start_app() {
    verify_app_build
    limit=$(app_attempts "${1:-}")
    test -f .live-343 && test -f .pool-20261218 || exit 104
    test ! -e "run/app-$boot.pid" && test ! -e "logs/app-$boot.log" || exit 119
    test ! -e root/app/usr/src/app/upload/.external-branch || exit 43
    iptables -w 4 -C OUTPUT -o lo -d 127.0.0.1 -p tcp --dport 12283 -m owner ! --uid-owner 0 -j REJECT
    test "$(awk '$2~/[:,]2FFB$/ && $4=="0A"{s++}END{print s+0}' /proc/net/tcp /proc/net/tcp6)" = 0 || exit 137
    for status in proc dev/urandom dev/shm; do ismnt "$R/root/app/$status" || exit 111;done
    test "$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)" -gt 1900
    "$B" env -i HOME=/work TZ=Asia/Ho_Chi_Minh USER=immichsvc LOGNAME=immichsvc LANG=C.UTF-8 NODE_ENV=production IMMICH_ENV=production PATH=/usr/local/bin:/usr/bin:/bin:/usr/src/app/server/bin XDG_DATA_DIRS=/usr/lib/jellyfin-ffmpeg/share:/usr/local/share:/usr/share MAGICK_CONFIGURE_PATH=/etc/ImageMagick \
     IMMICH_BUILD_IMAGE=v4.0.1 IMMICH_SOURCE_REF=phonelab/4.0.1 IMMICH_SOURCE_COMMIT=56fce91a55f35794547d1698c6138d4e44f8ec34 IMMICH_REPOSITORY=minhtuan1407/immich IMMICH_REPOSITORY_URL=https://github.com/minhtuan1407/immich IMMICH_SOURCE_URL=https://github.com/minhtuan1407/immich/commit/56fce91a55f35794547d1698c6138d4e44f8ec34 \
     IMMICH_CONFIG_FILE=/config/immich.json IMMICH_ALLOW_SETUP=false IMMICH_HOST=127.0.0.1 IMMICH_PORT=12283 IMMICH_CONFIG_MACHINE_LEARNING_ENABLED=false IMMICH_CONFIG_FFMPEG_TRANSCODE=disabled IMMICH_CONFIG_FFMPEG_REALTIME_ENABLED=false IMMICH_MEDIA_LOCATION=/usr/src/app/upload IMMICH_WORKERS_INCLUDE=api,microservices IMMICH_ALLOW_EXTERNAL_PLUGINS=false \
     DB_VECTOR_EXTENSION=vectorchord DB_HOSTNAME=127.0.0.1 DB_PORT=15434 DB_DATABASE_NAME=livephoto DB_USERNAME=immich_app DB_PASSWORD_FILE=/config/db.secret \
     REDIS_HOSTNAME=127.0.0.1 REDIS_PORT=16384 REDIS_DBINDEX=0 REDIS_PASSWORD_FILE=/config/valkey.secret \
     NO_COLOR=1 CPU_CORES=2 UV_THREADPOOL_SIZE=4 MALLOC_ARENA_MAX=2 NODE_OPTIONS=--max-old-space-size=768 \
     "$B" setsid "$B" nohup "$B" chroot "$R/root/app" /usr/bin/setpriv --reuid=57042 --regid=57042 --groups=3003 --no-new-privs --bounding-set=-all --inh-caps=-all --ambient-caps=-all /bin/sh -ec 'cd /usr/src/app; exec /usr/bin/tini -s -g -- /bin/bash server/bin/start.sh' </dev/null >"logs/app-$boot.log" 2>&1 &
    pid=$!
    printf '%s\n' "$pid" >run/app-$boot.pid
    echo "Private Immich app-$boot launch requested, leader $pid"
    i=0
    while :;do
     test -e "/proc/$pid" && test "$(awk '/^Uid:/{print $2}' "/proc/$pid/status")" = 57042 || { test "$i" -lt 2 || exit 82; }
     if grep -q 'Microservices:NestApplication.*successfully started' "logs/app-$boot.log" &&
        grep -q 'Api:NestApplication.*successfully started' "logs/app-$boot.log" &&
        admin /usr/bin/python3 -c 'import http.client, json; h=http.client.HTTPConnection("127.0.0.1",12283,timeout=3);h.request("GET","/api/server/ping");r=h.getresponse();ok=r.status==200 and json.load(r).get("res")=="pong";h.close();raise SystemExit(0 if ok else 1)' 2>>"logs/readiness-$boot.log";then break;fi
     i=$((i+1));test "$i" -lt "$limit" || exit 83
     "$B" sleep 2
    done
    # Sign-in must still be mandatory before accepting client connections.
    admin /usr/bin/python3 -IB - <<'AUTH'
import http.client
c = http.client.HTTPConnection("127.0.0.1", 12283, timeout=4)
c.request("GET", "/api/users/me")
status = c.getresponse().status
c.close()
raise SystemExit(0 if status == 401 else 1)
AUTH
}
publish() {
    if [ -S root/edge/work/admin.sock ];then
     test ! -e "run/old-admin-$boot.sock" || exit 85
     mv root/edge/work/admin.sock "run/old-admin-$boot.sock"
    fi

    test ! -e run/edge-$boot.pid && test -f root/edge/etc/caddy/direct05.Caddyfile || exit 56
    test -z "$(ps -A -o UID,PID|awk '$1==57043{print $2}')" ||exit 57
    "$B" env -i HOME=/work PATH=/bin:/usr/bin XDG_DATA_HOME=/work/data XDG_CONFIG_HOME=/work/config LANG=C.UTF-8 GODEBUG=netdns=go GOMAXPROCS=2 GOMEMLIMIT=136MiB TMPDIR=/tmp "$B" setsid "$B" nohup "$B" chroot "$R/root/edge" /usr/bin/setpriv --reuid=57043 --regid=57043 --groups=3003 --no-new-privs --bounding-set=-all --inh-caps=-all --ambient-caps=-all /bin/caddy run --config /etc/caddy/direct05.Caddyfile --adapter caddyfile </dev/null >logs/edge-$boot.log 2>&1 &
    p=$!
    printf '%s\n' "$p" >run/edge-$boot.pid
    echo 'Isolated TLS endpoint requested' "$p"

    i=0
    until test -S root/edge/work/admin.sock && awk '$4=="0A"&&$8==57043 && $2~/:(01BB|08EB|08EC|9971)$/ {n++}END{exit n!=4}' /proc/net/tcp /proc/net/tcp6;do
     i=$((i+1));test "$i" -lt 40 || exit 86
     "$B" sleep 1
    done
}
