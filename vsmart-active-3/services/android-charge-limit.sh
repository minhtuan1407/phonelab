#!/system/bin/sh
# Install as /data/adb/service.d/29-vsmart-charge-limit.sh, root, mode 0700.
# Keeps the worn BVSM-530 between 75% and 80% and stops charging when hot.
# Commands: (none) runs the loop, once checks one time, status, pause, resume.
# Pause restores normal charging until resume, also across reboots.
# Any unreadable battery value restores normal charging.
set -u
umask 077

cmd=${CL_CMD:-/proc/mtk_battery_cmd/current_cmd}
bat=${CL_BAT:-/sys/class/power_supply/battery}
dir=${CL_DIR:-/data/adb/vsmart-charge-limit}
stop_at=80 start_at=75          # percent
hot=400 cool=380                # tenths of a degree C
always_below=30                 # percent: charge even when hot
sag_uv=3600000 sag_soc=50       # warn when voltage < 3.6 V at >= 50%
mkdir -p "$dir"

log() {
    [ -f "$dir/events.log" ] && [ "$(wc -c < "$dir/events.log")" -ge 65536 ] &&
        mv -f "$dir/events.log" "$dir/events.previous.log"
    echo "$(date '+%F %T') $*" >> "$dir/events.log"
}

num() { case $1 in ''|*[!0-9-]*) return 1 ;; esac; }

set_charging() { # on | off
    want="0 0"; [ "$1" = off ] && want="0 1"
    [ "$(cat "$cmd" 2>/dev/null)" = "$want" ] && return
    echo "$want" > "$cmd" && log "charging $1 soc=$soc temp=$temp uv=$uv"
}

check() {
    soc=$(cat "$bat/capacity" 2>/dev/null) temp=$(cat "$bat/temp" 2>/dev/null)
    uv=$(cat "$bat/voltage_now" 2>/dev/null)
    if [ -f "$dir/paused" ] || ! num "$soc" || ! num "$temp" || ! num "$uv"; then
        set_charging on; return
    fi
    charging=on; [ "$(cat "$cmd" 2>/dev/null)" = "0 1" ] && charging=off
    if [ "$soc" -lt "$always_below" ]; then charging=on
    elif [ "$soc" -ge "$stop_at" ] || [ "$temp" -ge "$hot" ]; then charging=off
    elif [ "$soc" -le "$start_at" ] && [ "$temp" -lt "$cool" ]; then charging=on
    fi
    set_charging $charging
    sag=no; [ "$soc" -ge "$sag_soc" ] && [ "$uv" -lt "$sag_uv" ] && sag=yes
    [ "$sag" = yes ] && [ ! -f "$dir/sag" ] && log "WARNING voltage sag soc=$soc uv=$uv temp=$temp"
    if [ "$sag" = yes ]; then : > "$dir/sag"; else rm -f "$dir/sag"; fi
}

case ${1:-loop} in
    once) check ;;
    pause) : > "$dir/paused"; check; log paused ;;
    resume) rm -f "$dir/paused"; log resumed; check ;;
    status)
        echo "paused=$([ -f "$dir/paused" ] && echo yes || echo no) cmd=$(cat "$cmd")"
        echo "soc=$(cat "$bat/capacity") status=$(cat "$bat/status") temp=$(cat "$bat/temp") uv=$(cat "$bat/voltage_now") ua=$(cat "$bat/current_now")"
        tail -n 5 "$dir/events.log" 2>/dev/null ;;
    loop)
        # ponytail: relies on the VM guard's wake lock; in deep sleep a check
        # is late, and the worst case is charging past 80% for that time.
        log started
        while :; do check; sleep 60; done ;;
    *) echo "usage: $0 [once|status|pause|resume]" >&2; exit 2 ;;
esac
