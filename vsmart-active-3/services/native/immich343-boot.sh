#!/system/bin/sh
# Called from service.d/30 after the normal low-power boot and Pi-hole/SSH.
# No retries once storage inspection begins. Do not run this from a cron job.
set -eu
umask 077
ulimit -c 0
V=/data/vsmart-native
R="$V/immich343-20261218"
A="$V/rootfs/admin"
D=/native/immich343-20261218
B=/data/adb/magisk/busybox
G="$V/bin/boot-power.sh"
cd "$R"
boot=$(cat /proc/sys/kernel/random/boot_id)
uuid() {
    case "$1" in ''|*[!a-f0-9-]*) return 1;; esac
    [ "${#1}" = 36 ]
}
uuid "$boot"
state=run/immich-boot.state
ticket=run/boot-incomplete
attempt="run/auto-$boot"
switch=private/autostart
case "${1:-}" in
    status)
        echo "Current Android boot $boot"
        if [ ! -f "$switch" ]; then echo disabled
        elif [ -e .boot-paused ] || [ -e .no-uploads ] || [ -e .no-public ]; then echo paused
        elif [ "$(cat "$switch")" = "$boot" ]; then echo 'armed for the next boot'
        else echo enabled; fi
        if [ -f "$state" ]; then cat "$state"; fi
        if [ -f run/immich-reconnect.state ]; then
            read -r last mode detail <run/immich-reconnect.state
            if [ "$last" = "$boot" ]; then
                echo "USB recovery $mode $detail"
                if [ "$mode" = watching ] && { [ ! -f run/immich-reconnect.lock ] ||
                    "$B" flock -n 8 8<run/immich-reconnect.lock; }; then
                    echo "USB monitor not running. Review the last receipt."
                fi
            fi
        fi
        if [ -d "$ticket" ]; then echo 'Startup or recovery incomplete. Review before retry.'; fi
        exit 0 ;;
    boot|watch) action=$1 ;;
    *) exit 64 ;;
esac
[ -f "$switch" ] || exit 0
[ "$(id -u)" = 0 ] && [ "$(getprop ro.product.device)" = coconut ] &&
    [ "$(getprop ro.adb.secure)" = 1 ] || exit 65
[ "$(readlink /proc/1/ns/mnt)" = "$(readlink /proc/self/ns/mnt)" ] || exit 66
[ "$(pwd -P)" = "$R" ] && [ "$(stat -c %a:%u .)" = 700:0 ] || exit 67
[ ! -L "$switch" ] && [ "$(stat -c %a:%u "$switch")" = 600:0 ] || exit 68
installed=$(cat "$switch")
uuid "$installed"
[ "$installed" != "$boot" ] || exit 0

allowed() {
    [ -f .owner ] && [ -f .live-343 ] && [ -f .pool-20261218 ] &&
    [ -f "$V/config/hdd-maintenance" ] && [ -f "$V/config/immich-paused" ] &&
    [ -f "$V/config/camera-paused" ] && [ ! -e .boot-paused ] &&
    [ ! -e .no-public ] && [ ! -e .no-uploads ] &&
    [ -f "$switch" ] && [ "$(cat "$switch")" = "$installed" ]
}
allowed || exit 69
power() {
    sh "$G" is-ready && sh "$G" power &&
        [ "$(cat /sys/class/dual_role_usb/dual-role-type_c_port0/data_role)" = host ]
}
network() {
    [ "$(getprop sys.user.0.ce_available)" = true ] || return 1
    addresses=$(ip -o -4 addr show) || return 1
    printf '%s\n' "$addresses" | "$B" awk '$2=="wlan0" && $4=="192.168.50.55/24"{n++}
        END{exit n!=1}' || return 1
    tunnel=$(printf '%s\n' "$addresses" | "$B" awk '
        $2~/^tun[0-9]+$/ && $4=="10.77.0.12/32" {n++;dev=$2}
        END{if(n!=1)exit 1; print dev}') || return 1
    ip -4 route show table "$tunnel" | "$B" awk -v dev="$tunnel" '
        $1=="10.77.0.0/16" && $2=="dev" && $3==dev {n++} END{exit n!=1}'
}
attached() {
    count=0
    for device in /sys/block/sd?; do
        [ -e "$device/${device##*/}1/size" ] || return 1
        count=$((count+1))
    done
    [ "$count" = 2 ]
}
ready() { allowed && power && network && attached; }

if [ "$action" = watch ]; then
    test -f private/reconnect.sha256
    test ! -e "$ticket" && test "$(cat "$state")" = "$boot online complete" || exit 71
    . "$V/bin/immich343-runtime.sh"
    . "$V/bin/immich343-reconnect.sh"
    identify
    watch_online
    exit 0
fi

# Concurrent hooks must never start two stacks, including the flex fallback.
if ! mkdir "$attempt" 2>/dev/null; then
    [ -d "$attempt" ] || exit 70
    exit 0
fi
stage=precheck
record() {
    printf '%s %s %s\n' "$boot" "$1" "$stage" >"$attempt/next"
    mv -f "$attempt/next" "$state"
    printf '%s %s %s\n' "$boot" "$1" "$stage" >>logs/boot.log
}
finish() {
    code=$?
    trap - EXIT HUP INT TERM
    if [ "$code" != 0 ]; then record review; fi
    exit "$code"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM
[ ! -e "$ticket" ] && [ ! -e "run/manual-$boot" ] || exit 71

# If USB or Wi-Fi comes back late, require another continuous 30 seconds.
# Do not probe either disk while waiting. One line per state transition.
stage=waiting
record waiting
since=0
last=0
required=30
while :; do
    allowed || exit 72
    if ! power; then reason=power; required=300
    elif ! network; then reason=network
    elif ! attached; then reason=drives
    else reason=settling; fi
    if [ "$reason" != "$stage" ]; then stage=$reason; record waiting; fi
    if [ "$reason" = settling ]; then
        read -r up rest < /proc/uptime
        now=${up%%.*}
        case "$now" in ''|*[!0-9]*) exit 73;; esac
        if [ "$last" = 0 ] || [ "$now" -lt "$last" ] || [ $((now-last)) -gt 15 ]; then
            since=$now
        fi
        last=$now
        if [ $((now-since)) -ge "$required" ]; then break; fi
    else
        last=0
    fi
    "$B" sleep 5
done

# Use a durable hold across kernel restarts. No implicit recovery from a
# failed mount, damaged volume, stale startup or failed private service.
stage=preflight
. "$V/bin/immich343-runtime.sh"
mkdir "$ticket"
echo "$boot" >"$ticket/boot"
"$B" sync "$ticket/boot" "$ticket" "$R/run"
step() {
    stage=$1
    if [ "$#" = 2 ]; then stage="$stage-$2"; fi
    record checking
    ready || exit 74
    # Run as a simple command. A shell conditional here suppresses errexit
    # in every nested function, allowing a failed safety check to be ignored.
    "$@"
}
step preflight
for drive in Blue Black; do step protect "$drive"; done
for drive in Blue Black; do step audit_ro "$drive"; done
step prepare_private
step recover_local
step catalog
for drive in Blue Black; do step close_ro "$drive"; done
for drive in Blue Black; do step activate "$drive"; done
step merge_pool
step prove_pool
step start_app
step prove_pool
step publish
stage=complete
mv "$ticket" "$attempt/complete"
"$B" sync "$attempt" "$R/run"
record online
trap - EXIT HUP INT TERM
if [ -f private/reconnect.sha256 ]; then
    . "$V/bin/immich343-reconnect.sh"
    watch_online
fi
