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

# Use only the canonical mounts in PID 1's namespace. With Blue safely
# detached the three other IDs must still match the original receipt.
topology() {
    "$B" awk -v a="$R/data/Blue" -v b="$R/data/Black" -v p="$pool" -v u="$target" \
        -v isolated="${1:-0}" \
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
        if (bad || !id[b] || !id[p] || !id[u] || dev[p]!=dev[u]) exit 1
        if (isolated) {
            if (id[a]) exit 1
            print id[b],id[p],id[u]
        } else {
            if (!id[a]) exit 1
            print id[a],id[b],id[p],id[u]
        }
    }' /proc/1/mountinfo
}

remember_mounts() {
    read -r blue_dev <"/sys/block/$blue/${blue}1/dev"
    read -r black_dev <"/sys/block/$black/${black}1/dev"
    mounts=$(topology)
    io_last=0 blue_sample= black_sample= stall=
    blue_since=0 black_since=0
    edge_last=0 edge_misses=0 edge_attempted=0
}

# Service time keeps increasing even if the same requests are stuck. Compare
# completions, sectors and outstanding requests. Never open the media to poll.
sample_io() {
    sample= kind=idle
    read -r rd rm rs rt wr wm ws wt flying rest <"/sys/block/$1/stat" || return 1
    case "$flying" in ''|*[!0-9]*) return 1;; 0) return 0;; esac
    read -r pending_r pending_w <"/sys/block/$1/inflight" || return 1
    read -r done_count <"/sys/block/$1/device/iodone_cnt" || return 1
    sample="$rd:$rs:$wr:$ws:$flying:$pending_r:$pending_w:$done_count"
    kind=busy
    if [ "$pending_r" = "$flying" ] && [ "$pending_w" = 0 ]; then kind=read; fi
}

observe_io() {
    stall=
    if [ "$io_last" = 0 ] || [ "$now" -lt "$io_last" ] || [ $((now-io_last)) -gt 20 ]; then
        blue_sample= black_sample=
    fi
    io_last=$now
    sample_io "$blue" || { io_last=0; return 1; }
    if [ -z "$sample" ] || [ "$blue_sample" != "$sample" ]; then blue_since=$now; fi
    blue_sample=$sample
    sample_io "$black" || { io_last=0; return 1; }
    if [ -z "$sample" ] || [ "$black_sample" != "$sample" ]; then black_since=$now; fi
    black_sample=$sample
    if [ $((now-blue_since)) -ge 180 ]; then
        stall=unsafe
    elif [ $((now-black_since)) -ge 180 ]; then
        stall=unsafe
        if [ -z "$blue_sample" ] && [ "$kind" = read ]; then stall=black-read; fi
    fi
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
    optin=private/black-read-recovery
    enrolled=
    if [ -f "$optin" ] && [ ! -L "$optin" ] && [ "$(stat -c %u:%a "$optin")" = 0:600 ]; then
        enrolled=$(cat "$optin")
    fi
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
    count=0 previous= quiet=0
    while :; do
        # After the gateway has closed, Caddy can retain idle sockets.
        # Allow only a normal TERM if exactly the same empty connections
        # remain for 30 seconds during a read stall. No data interruption
        # is permitted until all connections and the listener are gone.
        clients=$(awk '$2~/:2FFB$/ && $4=="01" {
            if ($5!="00000000:00000000" || $8!=57042 || $10!~/^[1-9][0-9]*$/) busy=1
            print $10
        } END{if(busy) print "busy"}' /proc/net/tcp /proc/net/tcp6)
        if [ -z "$clients" ]; then break; fi
        if [ "${1:-}" = stall ] && [ "$previous" = "$clients" ]; then
            case "$clients" in *busy*) quiet=0;; *) quiet=$((quiet+1));; esac
            if [ "$quiet" -ge 15 ]; then break; fi
        else
            quiet=0
        fi
        previous=$clients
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
    if [ "${1:-}" = stall ]; then stalled_pair 0; fi
    kill -TERM "$leader"
    wait_app_exit "${1:-}"
}

wait_app_exit() {
    count=0
    while :; do
        users=$(ps -A -o UID,PID)
        if awk '$2~/:2FFB$/ && ($4=="0A"||$4=="01"){bad=1} END{exit bad+0}' /proc/net/tcp /proc/net/tcp6; then
            if printf '%s\n' "$users" | awk '$1==57042 {bad=1}END{exit (bad||NR<2)}'; then break; fi
            # A defunct worker can be blocked in the kernel on the last
            # FUSE read. The helper rejects any live app before isolation.
            if [ "${1:-}" = stall ] && [ "$count" -ge 15 ]; then break; fi
        fi
        count=$((count+1))
        test "$count" -lt 60
        "$B" sleep 1
    done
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
    if [ "$1" = 1 ]; then
        test "$(topology 1)" = "${mounts#* }"
        set -- "$target" "$pool" "$R/data/Black"
    else
        test "$(topology)" = "$mounts"
        set -- "$target" "$pool" "$R/data/Black" "$R/data/Blue"
    fi
    for nested in "$target/backups/yucca" "$pool/backups/yucca"; do
        if ismnt "$nested"; then
            "$B" umount "$nested" || :
            # A stale bind can vanish during lookup. Require actual absence.
            "$B" awk -v p="$nested" '$5==p{bad=1} END{exit (bad || !NR)}' /proc/1/mountinfo
        fi
    done
    for m in "$@"; do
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

begin_maintenance() {
    clock_now
    event="usb-$system_boot-$now"
    phase=maintenance
    mkdir "$ticket"
    echo "$system_boot" >"$ticket/boot"
    "$B" sync "$ticket/boot" "$ticket" "$R/run"
    watch_record recovering "$phase"
    gateway_config
    edge343 reload --config /etc/caddy/hold05.Caddyfile --adapter caddyfile </dev/null >"logs/hold-$event.log" 2>&1
}

recover_pair() {
    begin_maintenance
    phase=stop
    stop_app
    finish_recovery 0
}

# This path never becomes a fallback for a failed replug. All of its
# prerequisites must be positively established on the original devices.
check_enrollment() {
    pin_check
    test -n "$enrolled"
    test -f "$optin" && test ! -L "$optin" || exit 95
    test "$(stat -c %u:%a "$optin")" = 0:600
    test "$(cat "$optin")" = "$enrolled"
    test "$(cat "$ticket/boot")" = "$system_boot"
    test ! -e "$ticket/black-once"
}

clean_pages() {
    "$B" awk '
        /^BdiWriteback:/ {a++}
        /^BdiReclaimable:/ {b++}
        /^Bdi(Writeback|Reclaimable):/ && ($2!~/^0+$/ || $3!="kB") {bad=1}
        END {exit (a!=1 || b!=1 || bad)}' "/sys/kernel/debug/bdi/$1/stats"
}

stalled_pair() {
    check_enrollment
    ready
    link_intact
    if [ "$1" = 1 ]; then
        test "$(topology 1)" = "${mounts#* }"
        readonly_member Blue
        unmounted Blue
    else
        test "$(topology)" = "$mounts"
        member Blue
        clean_pages "$blue_dev-fuseblk"
    fi
    member Black
    clean_pages "$(cat "/sys/block/$blue/dev")"
    clean_pages "$(cat "/sys/block/$black/dev")"
    clean_pages "$black_dev-fuseblk"
    clean_pages "$("$B" awk -v p="$pool" '$5==p{print $3}' /proc/1/mountinfo)"
    sample_io "$blue"
    test -z "$sample"
    sample_io "$black"
    test "$sample" = "$black_sample" && test "$kind" = read || exit 95
}

black_port() {
    admin /usr/bin/python3 -IB /native/bin/immich343-stall.py "$1" "$blue" "$black" "$leader" "$black_sample" </dev/null
}

# Run in a subshell. Preserve the old device names for stale mount checks.
protect_returned_black() (
    old_blue=$blue_id old_black=$black_id
    identify
    test "$blue_id" = "$old_blue"
    test "$black_id" != "$old_black"
    readonly_member Blue
    unmounted Blue
    member Black
    returned=$(cat "$sys/${disk}1/dev")
    test "$returned" != "$black_dev"
    # The previous Black is still mounted. Protect only its new instance.
    "$B" awk -v dev="$returned" -v part="$part" -v disk="$whole" '
        $3==dev || $(NF-1)==part || $(NF-1)==disk {bad=1}
        END{exit (bad || !NR)}' /proc/1/mountinfo
    "$B" blockdev --setro "$part"
    "$B" blockdev --setro "$whole"
    readonly_member Black
)

wait_black() {
    tries=0
    while :; do
        allowed
        pin_check
        test "$(instance "$blue")" = "$blue_id"
        if ready && ! link_intact && idle_disks; then
            newpair=$("$B" stat -Lc '%d:%i' /sys/block/sd? /dev/block/sd?1)
            protect_returned_black
            test "$newpair" = "$("$B" stat -Lc '%d:%i' /sys/block/sd? /dev/block/sd?1)"
            break
        fi
        tries=$((tries+1))
        test "$tries" -le 45
        "$B" sleep 2
    done
    wait_app_exit
}

recover_stall() {
    begin_maintenance
    phase=stalled-io
    test "$stall" = black-read
    stalled_pair 0
    phase=stop
    stop_app stall
    phase=isolate
    watch_record recovering "$phase"
    stalled_pair 0
    black_port check
    stalled_pair 0
    "$B" umount "$R/data/Blue"
    protect Blue
    phase=black-port
    watch_record recovering "$phase"
    stalled_pair 1
    black_port interrupt
    phase=rejoin
    watch_record waiting "$phase"
    wait_black
    finish_recovery 1
}

finish_recovery() {
    phase=settling
    watch_record waiting "$phase"
    settle_pair
    if [ "$1" = 1 ]; then test "$prior" = "$newpair"; fi
    # Keep the original mount identity until normal unmounts have finished.
    phase=detach
    watch_record recovering "$phase"
    detach_pair "$1"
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

# No network traffic on a normal poll. A missing 443 listener is actionable
# only if the other Caddy sockets and private API are intact and idle.
edge_state() {
    "$B" awk '
        $4=="0A" && $2~/:01BB$/ {used++; if ($8==57043) live++}
        $4=="0A" && $8==57043 {
            if ($2~/:08EB$/) a++
            if ($2~/:08EC$/) b++
            if ($2~/:9971$/) c++
        }
        $4=="0A" && $2~/:2FFB$/ && $8==57042 {api++}
        $4=="01" && $2~/:(2FFB|08EB|08EC|9971|01BB)$/ {busy=1}
        END {
            if (live==1 && used==1) print "up"
            else if (!used && !busy && a==1 && b==1 && c==1 && api==1) print "missing"
            else print "wait"
        }' /proc/net/tcp /proc/net/tcp6
}

watch_edge() {
    if [ ! -r /proc/net/tcp ] || [ ! -r /proc/net/tcp6 ]; then return 0; fi
    if [ "$edge_last" -ne 0 ] && [ $((now-edge_last)) -lt 30 ]; then return 0; fi
    if [ $((now-edge_last)) -gt 45 ]; then edge_misses=0; fi
    edge_last=$now
    case "$(edge_state)" in
        up) if [ "$edge_attempted" = 1 ]; then watch_record watching https-restored; fi
            edge_misses=0 edge_attempted=0; return 0 ;;
        missing) ;;
        *) edge_misses=0; return 0 ;;
    esac
    if [ -n "$blue_sample$black_sample" ] || [ -e "$ticket" ] || ! ready; then
        edge_misses=0; return 0
    fi
    edge_misses=$((edge_misses+1))
    if [ "$edge_misses" -lt 3 ] || [ "$edge_attempted" = 1 ]; then return 0; fi
    phase=https
    gateway_config
    # Only restore the same live configuration. Never undo maintenance.
    if edge343 adapt --config /etc/caddy/direct05.Caddyfile --adapter caddyfile </dev/null 2>/dev/null |
        admin /usr/bin/python3 -IB /native/bin/immich343-stall.py live-profile 2>/dev/null; then
        verify_rules
        if ready && link_intact && idle_disks && pin_check && [ ! -e "$ticket" ] &&
            [ "$(topology)" = "$mounts" ] && [ "$(edge_state)" = missing ]; then
            edge_attempted=1
            watch_record watching https-review
            if edge343 reload --force --config /etc/caddy/direct05.Caddyfile --adapter caddyfile \
                </dev/null >"logs/https-$system_boot-$now.log" 2>&1 && [ "$(edge_state)" = up ]; then
                watch_record watching https-restored
                edge_misses=0 edge_attempted=0
            fi
        fi
    else
        edge_attempted=1
        watch_record watching https-review
    fi
    phase=watch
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
            if link_intact; then
                clock_now
                if ! observe_io; then continue; fi
                if [ -n "$stall" ]; then
                    recover_stall
                    phase=watch
                else
                    watch_edge
                fi
                continue
            fi
            io_last=0
            "$B" sleep 1
            if ! allowed || ! pin_check; then break; fi
            if link_intact; then continue; fi
            recover_pair
            phase=watch
        done
        watch_record stopped operator
    )
}
