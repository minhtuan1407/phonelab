#!/system/bin/sh
# Magisk boot entry. Start ART only when an approved bridge is Android-owned.
set -eu
umask 077
base=/data/adb/vsmart-usb-reconnect
bb=/data/adb/magisk/busybox
state=/dev/.vsmart-usb-reconnect
[ "$(getprop ro.product.device)" = coconut ] || exit 1
case "${1:-boot}" in
    boot)
        "$bb" setsid /system/bin/sh "$0" lock </dev/null >/dev/null 2>&1 &
        exit 0 ;;
    lock)
        mkdir -p "$state"
        exec "$bb" flock -n "$state/lock" /system/bin/sh "$0" watch ;;
    watch) ;;
    *) exit 2 ;;
esac
while :; do
    if [ ! -s "$base/drives" ]; then sleep 5; continue; fi
    for interface in /sys/bus/usb/drivers/usb-storage/*:* /sys/bus/usb/drivers/uas/*:*; do
        [ -d "$interface" ] || continue
        name=${interface##*/}
        port=${name%%:*}
        usb=/sys/bus/usb/devices/$port
        IFS= read -r vid <"$usb/idVendor" || continue
        IFS= read -r pid <"$usb/idProduct" || continue
        IFS= read -r number <"$usb/devnum" || continue
        known=0
        while read -r pair serial uuid; do
            if [ "$pair" = "$vid:$pid" ]; then known=1; break; fi
        done <"$base/drives"
        [ "$known" = 1 ] || continue
        read -r uptime rest </proc/uptime
        now=${uptime%%.*}
        last='' next=0 previous=''
        if [ -r "$state/$port" ]; then read -r last next previous <"$state/$port" || true; fi
        if [ "$last" = "$number" ] && [ "$now" -lt "$next" ]; then continue; fi
        result=$("$bb" timeout -s KILL 65 env CLASSPATH="$base/reconnect.jar" /system/bin/app_process /system/bin UsbReconnect attach "$port" 2>&1) || true
        case "$result" in
            "disk is outside the approved list") delay=90 ;;
            "waiting for "*) delay=4 ;;
            *) delay=15 ;;
        esac
        [ -n "$result" ] || result="handoff process returned no status"
        result=$(printf '%s' "$result" | "$bb" tr '\n' ' ' | "$bb" cut -c1-200)
        if [ "$last" != "$number" ] || [ "$result" != "$previous" ]; then
            /system/bin/log -t VsmartUsbReconnect "$port: $result"
        fi
        printf '%s %s %s\n' "$number" "$((now + delay))" "$result" >"$state/$port"
    done
    sleep 3
done
