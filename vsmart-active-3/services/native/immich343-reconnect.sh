#!/system/bin/sh
# Sourced by immich343-boot.sh after a successful start. Requires set -eu.
# Poll kernel metadata only. Do not open files on a disappearing USB volume.
clock_now() {
    read -r up rest </proc/uptime
    now=${up%%.*}
    case "$now" in ''|*[!0-9]*) exit 91;; esac
}

watch_record() {
    printf '%s %s %s\n' "$system_boot" "$1" "$2" >run/immich-reconnect.new
    mv -f run/immich-reconnect.new run/immich-reconnect.state
    printf '%s %s %s %s\n' "$(date '+%F %T')" "$system_boot" "$1" "$2" >>logs/reconnect.log
}

pin_check() {
    test -f "$pin" && test ! -L "$pin" && test "$(stat -c %u:%a "$pin")" = 0:600 &&
        test "$(cat "$pin")" = "$pins"
}

gateway_config() {
    pin_check
    for mode in hold05 direct05; do
        cfg=root/edge/etc/caddy/$mode.Caddyfile
        test -f "$cfg" && test ! -L "$cfg" || exit 92
        actual=$(sha256sum "$cfg")
        case "$mode" in
            hold05) test "${actual%% *}" = "${pins% *}" ;;
            direct05) test "${actual%% *}" = "${pins#* }" ;;
        esac
    done
}

# The admin chroot has aliases for all these mounts. Use only the four
# canonical paths in PID 1's namespace. A stale nested bind may disappear.
topology() {
    "$B" awk -v a="$R/data/Blue" -v b="$R/data/Black" -v p="$pool" -v u="$target" \
        -v ad="$blue_dev" -v bd="$black_dev" -v ap="/dev/block/${blue}1" -v bp="/dev/block/${black}1" '
    $5==a || $5==b || $5==p || $5==u {
        if (++seen[$5]!=1 || $4!="/" || $6!~/^rw,/) bad=1
        if ($5==a && ($3!=ad || $(NF-2)!="fuseblk" || $(NF-1)!=ap)) bad=1
        if ($5==b && ($3!=bd || $(NF-2)!="fuseblk" || $(NF-1)!=bp)) bad=1
        if (($5==p || $5==u) && ($(NF-2)!="fuse.mergerfs" || $(NF-1)!="Immich")) bad=1
        id[$5]=$1; dev[$5]=$3
    }
    $5==u"/backups/yucca" || $5==p"/backups/yucca" {
        if (++nested[$5]!=1 || $4!~/\/data\/backup-state$/) bad=1
    }
    END {
        if (bad || !id[a] || !id[b] || !id[p] || !id[u] || dev[p]!=dev[u]) exit 1
        print id[a],id[b],id[p],id[u]
    }' /proc/1/mountinfo
}

remember_mounts() {
    read -r blue_dev <"/sys/block/$blue/${blue}1/dev"
    read -r black_dev <"/sys/block/$black/${black}1/dev"
    mounts=$(topology)
}

link_intact() {
    # A replug can reuse both the letter and the major:minor number.
    test -r "/sys/block/$blue/${blue}1/dev" && test -r "/sys/block/$black/${black}1/dev" &&
    seen_blue=$(instance "$blue" 2>/dev/null) && test "$blue_id" = "$seen_blue" &&
    seen_black=$(instance "$black" 2>/dev/null) && test "$black_id" = "$seen_black"
}

watch_init() {
    system_boot=$boot
    target="$R/root/app/usr/src/app/upload"
    pool="$R/data/Pool"
    pin=private/reconnect.sha256
    session_file="run/app-current-$system_boot"
    allowed
    test ! -e "$ticket" && test ! -e "run/manual-$system_boot" || exit 91
    test "$(cat "$state")" = "$system_boot online complete"
    pins=$(cat "$pin")
    gateway_config
    remember_mounts
    link_intact
}

# Never signal an unrelated process or force a busy application to exit.
stop_app() {
    session=$system_boot
    if [ -f "$session_file" ]; then session=$(cat "$session_file"); fi
    case "$session" in ''|*[!a-z0-9-]*) exit 93;; esac
    leader=$(cat "run/app-$session.pid")
    case "$leader" in ''|0*|1|*[!0-9]*) exit 93;; esac
    count=0
    while :; do
        clients=$(awk '$2~/:2FFB$/ && $4=="01"{n++} END{print n+0}' /proc/net/tcp /proc/net/tcp6)
        if [ "$clients" = 0 ]; then break; fi
        count=$((count+1))
        test "$count" -lt 30
        "$B" sleep 2
    done
    # A writable media handle may contain an unfinished upload. Preserve it
    # for review and never try to repair or delete it on a reconnect.
    users=$(ps -A -o UID,PID)
    workers=$(printf '%s\n' "$users" | awk '$1==57042 {print $2}')
    test -n "$workers"
    for worker in $workers; do
        "$B" awk -v ids="$mounts" '
            BEGIN{n=split(ids,id," ");for(i=1;i<=n;i++) disk[id[i]]=1}
            FNR==1 {mode=-1}
            $1=="flags:" {mode=substr($2,length($2),1)%4}
            $1=="mnt_id:" && ($2 in disk) && mode!=0 {bad=1}
            END{exit (bad||!NR)}' /proc/"$worker"/fdinfo/*
    done
    test "$(readlink "/proc/$leader/root")" = "$R/root/app"
    test "$(cat "/proc/$leader/comm")" = tini
    test "$(awk '/^Uid:/{print $2}' "/proc/$leader/status")" = 57042
    kill -TERM "$leader"
    count=0
    while :; do
        users=$(ps -A -o UID,PID)
        if printf '%s\n' "$users" | awk '$1==57042 {bad=1}END{exit (bad||NR<2)}'; then break; fi
        count=$((count+1))
        test "$count" -lt 60
        "$B" sleep 1
    done
    awk '$2~/:2FFB$/ && ($4=="0A"||$4=="01"){bad=1}END{exit bad+0}' /proc/net/tcp /proc/net/tcp6
}

idle_disks() {
    for node in /sys/block/sd?; do
        [ -e "$node" ] || continue
        read -r r rm rs rt w wm ws wt pending rest <"$node/stat" || return 1
        test "$pending" = 0 || return 1
    done
}

wait_idle() {
    tries=0
    while ! idle_disks; do
        tries=$((tries+1))
        test "$tries" -le 30
        "$B" sleep 1
    done
    pin_check
    ready
    test "$prior" = "$("$B" stat -Lc '%d:%i' /sys/block/sd? /dev/block/sd?1)"
}

detach_pair() {
    wait_idle
    test "$(topology)" = "$mounts"
    if ismnt "$target/backups/yucca"; then "$B" umount "$target/backups/yucca"; fi
    for m in "$target" "$pool" "$R/data/Black" "$R/data/Blue"; do
        wait_idle
        "$B" umount "$m"
        if ismnt "$m"; then exit 94; fi
    done
    awk '$3~/^8:/ || / - fuseblk / || / - fuse.mergerfs / {bad=1} END{exit bad+0}' /proc/1/mountinfo
}

# Require five continuous minutes of the same two kernel instances,
# power, USB roles and network. Do not turn a polling gap into stable time.
settle_pair() {
    since=0 last=0 prior=''
    while :; do
        allowed
        pin_check
        clock_now
        if ready &&
            pair=$("$B" stat -Lc '%d:%i' /sys/block/sd? /dev/block/sd?1 2>/dev/null); then
            if [ "$prior" != "$pair" ] || [ "$last" = 0 ] || [ "$now" -lt "$last" ] ||
               [ $((now-last)) -gt 20 ]; then since=$now; fi
            prior=$pair last=$now
            if [ $((now-since)) -ge 300 ]; then break; fi
        else
            last=0
        fi
        "$B" sleep 10
    done
}

check_services() {
    test "$(pg343 psql -XqAt -v ON_ERROR_STOP=1 -d livephoto -c 'SELECT current_database()' </dev/null)" = livephoto
    guest343 queue /bin/sh -eu -c 'export VALKEYCLI_AUTH=$(cat /work/auth); valkey-cli -h 127.0.0.1 -p 16384 PING' </dev/null |grep -qx PONG
    verify_rules
}

next_step() {
    phase=$1
    watch_record recovering "$phase"
    pin_check
    ready
    link_intact
    "$@"
}

recover_pair() {
    clock_now
    event="usb-$system_boot-$now"
    phase=maintenance
    mkdir "$ticket"
    echo "$system_boot" >"$ticket/boot"
    "$B" sync "$ticket/boot" "$ticket" "$R/run"
    watch_record recovering "$phase"
    gateway_config
    edge343 reload --config /etc/caddy/hold05.Caddyfile --adapter caddyfile </dev/null >"logs/hold-$event.log" 2>&1
    phase=stop
    stop_app
    phase=settling
    watch_record waiting "$phase"
    settle_pair
    # Keep the original mount identity until normal unmounts have finished.
    phase=detach
    watch_record recovering "$phase"
    detach_pair
    phase=identify
    identify
    test "$prior" = "$("$B" stat -Lc '%d:%i' /sys/block/sd? /dev/block/sd?1)"
    link_intact
    # Each pass has fresh append-only audit and PID paths. Never restart the
    # internal database or queue, and never reuse the earlier startup record.
    boot=$event
    for side in Blue Black; do next_step protect "$side"; done
    for side in Blue Black; do next_step audit_ro "$side"; done
    next_step check_services
    next_step catalog
    for side in Blue Black; do next_step close_ro "$side"; done
    for side in Blue Black; do next_step activate "$side"; done
    next_step merge_pool
    next_step prove_pool
    next_step start_app
    next_step prove_pool
    phase=resume
    remember_mounts
    gateway_config
    ready
    link_intact
    echo "$event" >"$session_file.new"
    mv -f "$session_file.new" "$session_file"
    "$B" sync "$session_file" "$R/run"
    edge343 reload --config /etc/caddy/direct05.Caddyfile --adapter caddyfile </dev/null >"logs/live-$event.log" 2>&1
    boot=$system_boot
    mv "$ticket" "run/complete-$event"
    "$B" sync "$R/run"
    watch_record watching "$event"
}

watch_exit() {
    code=$?
    trap - EXIT HUP INT TERM
    if [ "$code" != 0 ]; then watch_record review "$phase"; fi
    exit "$code"
}

watch_online() {
    # Only this waiting shell owns the lock. Children never pass it to a daemon.
    exec 9>>run/immich-reconnect.lock
    "$B" flock -n 8 8>&9 || exit 96
    (
        exec 9>&-
        watch_init
        phase=watch
        trap watch_exit EXIT
        trap 'exit 1' HUP INT TERM
        watch_record watching "$system_boot"
        while allowed && pin_check; do
            "$B" sleep 10
            if ! allowed || ! pin_check; then break; fi
            if link_intact; then continue; fi
            "$B" sleep 1
            if ! allowed || ! pin_check; then break; fi
            if link_intact; then continue; fi
            recover_pair
            phase=watch
        done
        watch_record stopped operator
    )
}
