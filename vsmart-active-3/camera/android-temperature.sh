#!/system/bin/sh
# Magisk service.d entry on the Vsmart. Send a fresh gauge reading to the app's
# permission-protected receiver. No temperature or camera history is written.
set -u
[ "$(getprop ro.product.device)" = coconut ] || exit 1
bb=/data/adb/magisk/busybox
pkg=net.homelab.vsmartcamera
case "${1:-boot}" in
    boot)
        "$bb" setsid /system/bin/sh "$0" lock </dev/null >/dev/null 2>&1 &
        exit 0 ;;
    lock)
        umask 077
        mkdir -p /data/adb/vsmart-server || exit 1
        exec "$bb" flock -n /data/adb/vsmart-server/camera-thermal.lock /system/bin/sh "$0" watch ;;
    watch) ;;
    *) exit 2 ;;
esac
while :; do
    if pidof "$pkg" >/dev/null && [ "$(cat /sys/class/power_supply/battery/present 2>/dev/null)" = 1 ]; then
        if IFS= read -r sample </sys/class/power_supply/battery/temp && read -r uptime rest </proc/uptime; then
            seconds=${uptime%%.*}
            case "$sample" in ''|*[!0-9]*) ;; *)
                cmd activity broadcast --user 0 --receiver-registered-only -p "$pkg" \
                    -a "$pkg.TEMPERATURE" --ei deciC "$sample" --el elapsedSeconds "$seconds" >/dev/null 2>&1 ;;
            esac
        fi
    fi
    sleep 30
done
