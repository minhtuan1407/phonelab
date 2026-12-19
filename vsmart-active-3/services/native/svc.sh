#!/system/bin/sh
# Run an unpacked official container image natively on the rooted phone: a
# chroot with the image's command and environment, supervised and restarted.
# The phone kernel has no namespaces, so there is no Docker; every service
# shares Android's network, and its spec binds it to the right addresses.
#   svc.sh start|stop|restart|status|run NAME
# Specs:   /data/vsmart-native/specs/NAME.conf (shell variables, see below)
# Logs:    /data/vsmart-native/logs/NAME.log (rotated at 1 MiB)
set -u
R=/data/vsmart-native
B=/data/adb/magisk/busybox
umask 022

load() {
    name=$1
    ROOT=$R/rootfs/${name%%-*} ENVFILES= BINDS= ENV= CMD= WORKDIR=/ SHM=64m HOSTS=
    [ -f "$R/specs/$name.conf" ] || { echo "no spec for $name" >&2; exit 2; }
    . "$R/specs/$name.conf"
}

mounted() { "$B" grep -q " $1 " /proc/mounts; }

protected_library() {
    for item in "$R/config/hdd-maintenance" "$R/config/hdd-internal-overlay" \
        "$R/config/hdd-pool" "$R/config/hdd-pool.staged" "$R/run/hdd-pool.mount" \
        "$R/config/hdd-primary" "$R/immich-temporary"; do
        if [ -e "$item" ] || [ -L "$item" ]; then return 0; fi
    done
    return 1
}

require_view() {
    case "$(sh "$R/bin/hdd.sh" status)" in "mounted /dev/block/sd"[a-z]1) return 0 ;; esac
    echo "Immich requires a complete library mount" >&2
    exit 1
}

prepare() {
    cd "$ROOT" || exit 1
    for d in proc sys dev dev/shm tmp etc; do mkdir -p "$ROOT/$d"; done
    mounted "$ROOT/proc" || "$B" mount -t proc proc "$ROOT/proc"
    mounted "$ROOT/sys" || "$B" mount -o bind,ro /sys "$ROOT/sys"
    mounted "$ROOT/dev" || "$B" mount -o bind /dev "$ROOT/dev"
    # A plain bind of /dev leaves out Android's separate devpts mount; SSH and
    # anything else that needs a terminal requires it.
    mounted "$ROOT/dev/pts" || "$B" mount -o bind /dev/pts "$ROOT/dev/pts"
    mounted "$ROOT/dev/shm" || "$B" mount -t tmpfs -o "size=$SHM,mode=1777" shm "$ROOT/dev/shm"
    # BINDS: "host_path:container_path[:ro]" separated by spaces.
    for b in $BINDS; do
        src=${b%%:*} rest=${b#*:} dst=${rest%%:*} opt=${rest#*:}
        # Never cover, replace or create the managed mount with a plain bind.
        if [ "$name" = immich ] && [ "$dst" = /usr/src/app/upload ] && protected_library; then
            require_view
            continue
        fi
        [ "$opt" = "$rest" ] && opt=rw
        [ -e "$src" ] || { echo "missing bind source $src" >&2; exit 1; }
        if [ -d "$src" ]; then mkdir -p "$ROOT$dst"; else mkdir -p "$ROOT$(dirname "$dst")"; [ -e "$ROOT$dst" ] || : > "$ROOT$dst"; fi
        mounted "$ROOT$dst" || { "$B" mount -o bind "$src" "$ROOT$dst" && [ "$opt" = ro ] && "$B" mount -o remount,bind,ro "$ROOT$dst"; }
    done
    printf '127.0.0.1 localhost %s\n::1 localhost\n' "$HOSTS" > "$ROOT/etc/hosts"
    printf 'nameserver 192.0.2.53\nnameserver 192.0.2.54\n' > "$ROOT/etc/resolv.conf"
}

run() {
    load "$1"
    if [ "$name" = immich ] && protected_library; then
        require_view
        sh "$R/bin/hdd.sh" check || exit 1
    fi
    prepare
    set --
    for f in $ENVFILES; do
        while IFS= read -r line || [ -n "$line" ]; do
            case "$line" in ''|\#*) ;; *=*) set -- "$@" "$line" ;; esac
        done < "$f"
    done
    old_ifs=$IFS; IFS='
'
    for e in $ENV; do set -- "$@" "$e"; done
    IFS=$old_ifs
    exec "$B" env -i HOME=/root "$@" "$B" chroot "$ROOT" /bin/sh -c "cd '$WORKDIR' && exec $CMD"
}

supervise() {
    name=$1 log=$R/logs/$1.log delay=5
    while :; do
        [ -f "$log" ] && [ "$("$B" stat -c %s "$log")" -gt 1048576 ] && mv -f "$log" "$log.1"
        echo "=== start $(date '+%F %T')" >> "$log"
        started=$("$B" date +%s)
        sh "$0" run "$name" >> "$log" 2>&1
        echo "=== exit $? $(date '+%F %T')" >> "$log"
        [ -f "$R/run/$name.stop" ] && exit 0
        # Back off up to 5 minutes when it keeps failing quickly.
        if [ $(( $("$B" date +%s) - started )) -lt 60 ]; then delay=$((delay * 2)); [ $delay -gt 300 ] && delay=300; else delay=5; fi
        sleep $delay
    done
}

pid() { [ -f "$R/run/$1.pid" ] && cat "$R/run/$1.pid"; }
# All processes in session $1. The command name in /proc/PID/stat may contain
# spaces, so read the fields after its closing parenthesis: state ppid pgrp sid.
session() {
    sid=$1
    for f in /proc/[0-9]*/stat; do
        line=$(cat "$f" 2>/dev/null) || continue
        p=${f#/proc/}; p=${p%/stat}
        set -- ${line##*) }
        [ "${4:-}" = "$sid" ] && echo "$p"
    done
}
# Supervisors of service $1, found by command line, not by the pid file: two
# concurrent starts (boot loop and a manual start) can leave more than one.
sups() { "$B" pgrep -f "svc\.sh supervise $1\$"; }
alive() { [ -n "$(sups "$1")" ]; }

cmd=${1:-} name=${2:-}
[ -n "$name" ] || { echo "usage: $0 start|stop|restart|status|run NAME" >&2; exit 2; }
if [ -f "$R/config/immich-paused" ]; then
    case "$cmd" in
        start|restart|supervise|run)
            case "$name" in
                immich|postgres|valkey|camera-photo)
                    echo "$name paused after Immich migration" >&2
                    exit 1 ;;
            esac ;;
    esac
fi
mkdir -p "$R/run" "$R/logs"
case $cmd in
    run) run "$name" ;;
    start)
        if [ "$name" = immich ] && protected_library; then require_view; fi
        # mkdir is atomic: one concurrent start wins (mksh hides exec'd fds
        # from busybox flock). A lock left by a killed start expires in 10 s.
        lock=$R/run/$name.starting
        for i in $("$B" seq 10); do mkdir "$lock" 2>/dev/null && break; sleep 1; done
        mkdir "$lock" 2>/dev/null
        trap 'rmdir "$lock" 2>/dev/null' EXIT
        alive "$name" && { echo "$name already running"; exit 0; }
        rm -f "$R/run/$name.stop"
        "$B" setsid sh "$0" supervise "$name" </dev/null >/dev/null 2>&1 &
        echo $! > "$R/run/$name.pid"
        echo "$name started" ;;
    supervise) supervise "$name" ;;
    stop)
        : > "$R/run/$name.stop"
        # The supervisor leads its own session (setsid). A service can move
        # processes into new process groups (Immich does), so stop the whole
        # session rather than one process group.
        for p in $(sups "$name"); do
            kill -TERM $(session "$p") 2>/dev/null
        done
        for i in $("$B" seq 30); do alive "$name" || break; sleep 1; done
        for p in $(sups "$name"); do kill -KILL $(session "$p") 2>/dev/null; done
        rm -f "$R/run/$name.pid"; echo "$name stopped" ;;
    restart) sh "$0" stop "$name"; sh "$0" start "$name" ;;
    status) alive "$name" && echo "$name running (pid $(sups "$name" | tr '\n' ' '))" || echo "$name stopped" ;;
    *) echo "unknown command $cmd" >&2; exit 2 ;;
esac
