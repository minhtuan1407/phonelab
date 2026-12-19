#!/system/bin/sh
# One startup policy shared by the Magisk hooks and the flex safe-mode fallback.
# No network, restart, charger or thermal overrides. A failed start stays pending.
set -u
umask 077
R=/data/vsmart-native
B=/data/adb/magisk/busybox
state=$R/run/boot-power.state
ppm=/proc/ppm/policy
battery=/sys/class/power_supply/battery
vbus=/sys/devices/platform/charger/ADC_Charger_Voltage
role=/sys/class/dual_role_usb/dual-role-type_c_port0/power_role
[ "$(getprop ro.product.device)" = coconut ] || exit 1
read -r boot < /proc/sys/kernel/random/boot_id || exit 1
case "$boot" in *[!0-9a-f-]*|'') exit 1 ;; esac
[ "${#boot}" -eq 36 ] || exit 1

case "${1:-}" in
    mark|wait|ready)
        # Keep post-fs-data nonblocking. The second late-start caller may wait
        # for the first. The lock is never inherited by a service supervisor.
        mkdir -p "$R/run" "$R/logs" || exit 1
        action=$1
        set -- "$R/run/boot-power.lock" /system/bin/sh "$0" locked "$action"
        if [ "$action" = mark ]; then set -- -n "$@"; fi
        exec "$B" flock "$@" ;;
    locked) action=${2:-} ;;
    is-ready|status|power) action=$1 ;;
    *) exit 2 ;;
esac

note() { echo "$boot $*" >> "$R/logs/boot-power.log" || :; }
number() { case "$1" in ''|0?*|*[!0-9]*|??????????*) return 1 ;; esac; }
write_cpu() { echo "$2" > "$ppm/$1"; }

old='' phase='' misses=0 generation=0
if [ -f "$state" ]; then
    read -r old phase misses generation < "$state" || phase=invalid
    case "$misses" in [0-9]) ;; *) misses=0; phase=invalid ;; esac
    number "$generation" || phase=invalid
    case "$phase" in pending|released|ready) ;; *) phase=invalid ;; esac
fi
save() {
    # Persist only transitions. Do not log sensor samples or write each poll.
    printf '%s %s %s %s\n' "$boot" "$1" "$misses" "$2" > "$state.new" &&
        mv -f "$state.new" "$state" || return 1
    # Android 10's system sync takes no file arguments. Use the verified
    # Magisk applet to flush the marker and its rename without hitting the HDD.
    "$B" sync "$state" "$R/run" || note "could not flush $1 state"
    old=$boot; phase=$1; generation=$2
    note "$phase prior_failures=$misses server=$generation"
}
android() {
    [ "$(getprop sys.boot_completed)" = 1 ] || return 1
    server=$(getprop sys.system_server.start_count)
    number "$server" && [ "$server" -gt 0 ]
}
healthy() {
    android || return 1
    read -r supply < "$role" && [ "$supply" = sink ] || return 1
    read -r charging < "$battery/status" || return 1
    case "$charging" in Charging|Full) ;; *) return 1 ;; esac
    read -r mv < "$vbus" && number "$mv" && [ "$mv" -ge 4600 ] || return 1
    read -r uv < "$battery/voltage_now" && number "$uv" && [ "$uv" -ge 3970000 ] || return 1
    read -r temp < "$battery/temp" && number "$temp" && [ "$temp" -gt 0 ] && [ "$temp" -le 390 ]
}
# On this V530A, 1326000 kHz selects PPM index 10 on each cluster.
# A lower clock selected by the governor or thermal controller is normal.
capped() {
    grep -q '^PPM DLPT activate = 1$' "$ppm/dlpt_limit" &&
    grep -q '^cluster 0 fix core num = -1$' "$ppm/ut_fix_core_num" &&
    grep -q '^cluster 1 fix core num = -1$' "$ppm/ut_fix_core_num" &&
    "$B" awk '/^0: .*max_freq_idx = 10$/ {a++}
              /^1: .*max_freq_idx = 10$/ {b++}
              END {exit !(a==1 && b==1)}' "$ppm/hard_userlimit_max_cpu_freq"
}
case "$action" in
    power) healthy; exit $? ;;
    status) echo "boot=$boot saved=$old phase=$phase prior_failures=$misses server=$generation"; exit 0 ;;
    is-ready) [ "$boot" = "$old" ] && [ "$phase" = ready ] && android && [ "$generation" = "$server" ] && capped; exit $? ;;
    ready)
        [ "$boot" = "$old" ] && healthy && [ "$generation" = "$server" ] && capped || exit 1
        case "$phase" in
            released) misses=0; save ready "$server"; exit $? ;;
            ready) exit 0 ;;
            *) exit 1 ;;
        esac ;;
    mark|wait) ;;
    *) exit 2 ;;
esac

if [ "$old" != "$boot" ] || [ "$phase" = invalid ]; then
    if [ -f "$state" ] && [ "$phase" != ready ]; then
        if [ "$misses" -lt 9 ]; then misses=$((misses+1)); fi
    else
        misses=0
    fi
elif [ "$phase" = ready ] || [ "$phase" = released ]; then
    if healthy && [ "$generation" = "$server" ] && capped; then exit 0; fi
    # The supply or Android's framework changed before the last launch.
    misses=1
fi

small=2
[ "$misses" = 0 ] || small=1
low() {
    write_cpu hard_userlimit_max_cpu_freq "0 793000" &&
    write_cpu hard_userlimit_max_cpu_freq "1 793000" &&
    write_cpu ut_fix_core_num "$small 0"
}

low || exit 1
if [ "$old" != "$boot" ] || [ "$phase" != pending ]; then save pending 0 || exit 1; fi
[ "$action" = wait ] || exit 0

# flex can reassert its two-core limit during early init and after boot.
# The same system-server generation and safe supply must last 300 seconds.
qualify() {
    since='' last='' start=''
    while :; do
        if healthy && read -r up rest < /proc/uptime; then
            now=${up%%.*}
            number "$now" || return 1
            if [ "$start" != "$server" ] || [ -z "$last" ] ||
               [ "$now" -lt "$last" ] || [ $((now-last)) -gt 20 ]; then
                since=$now; start=$server
            fi
            last=$now
            if [ $((now-since)) -ge 300 ]; then return 0; fi
        else
            last=
        fi
        if ! grep -q "cluster 0 fix core num = $small" "$ppm/ut_fix_core_num" ||
           ! grep -q 'cluster 1 fix core num = 0' "$ppm/ut_fix_core_num" ||
           [ "$(grep -c 'max_freq_idx = 15' "$ppm/hard_userlimit_max_cpu_freq")" != 2 ]; then
            low || return 1
        fi
        sleep 5 || return 1
    done
}

step() {
    sleep 3 || return 1
    healthy && [ "$server" = "$start" ] || return 2
}
ramp() {
    grep -q 'PPM DLPT activate = 1' "$ppm/dlpt_limit" || return 1
    for cores in '2 0' '3 0' '4 0' '4 1' '4 2' '-1 -1'; do
        write_cpu ut_fix_core_num "$cores" || return 1
        step || return $?
    done
    for khz in 1014000 1326000; do
        write_cpu hard_userlimit_max_cpu_freq "0 $khz" &&
        write_cpu hard_userlimit_max_cpu_freq "1 $khz" || return 1
        step || return $?
    done
    capped
}
trap 'low' EXIT
trap 'exit 1' HUP INT TERM
while qualify; do
    if ramp; then
        save released "$server" || exit 1
        trap - EXIT HUP INT TERM
        exit 0
    else
        result=$?
        [ "$result" = 2 ] || { note 'CPU control failed'; exit 1; }
        low || exit 1
        note 'ramp interrupted; requalifying'
    fi
done
exit 1
