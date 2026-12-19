#!/bin/sh
# Watch Vsmart startup stages on this computer's USB port and Wi-Fi.
# Logs to cache/android-tools/startup-diagnostics/startup-<time>.log.
# When Android finishes booting, saves boot reason, pstore and power trace once.
# Stop with Ctrl-C.
set -u
here=$(cd "$(dirname "$0")" && pwd)
adb=${VSMART_ADB:-$here/cache/android-tools/platform-tools/adb}
[ -x "$adb" ] || adb=$(command -v adb) || { echo "adb not found" >&2; exit 1; }
ip=${VSMART_IP:-192.168.50.55}
dir=$here/cache/android-tools/startup-diagnostics
umask 077
mkdir -p "$dir"
log=$dir/startup-$(date +%Y%m%d-%H%M%S).log

say() { printf '%s %s\n' "$(date -Iseconds)" "$*" | tee -a "$log"; }

stage() {
    case $1 in
        2000) echo "preloader" ;;
        20ff) echo "off-mode charging (KPOC)" ;;
        201c|201d) echo "Android USB (ADB)" ;;
        "") echo "absent" ;;
        *) echo "unknown $1" ;;
    esac
}

say "watching USB 0e8d:* and $ip, log $log"
last_usb=x last_ping=x saved=0
while :; do
    usb=$(lsusb -d 0e8d: 2>/dev/null | sed -n 's/.*ID 0e8d:\([0-9a-f]*\).*/\1/p' | head -n 1)
    [ "$usb" != "$last_usb" ] && say "USB $(stage "$usb") ${usb:+0e8d:$usb}" && last_usb=$usb

    ping -c 1 -W 1 "$ip" >/dev/null 2>&1 && p=up || p=down
    [ "$p" != "$last_ping" ] && say "Wi-Fi ping $p" && last_ping=$p

    # ponytail: evidence saved once per run; restart the script for the next boot.
    if [ $saved = 0 ]; then
        serial=
        case $usb in 201c|201d) serial=$("$adb" devices | awk 'NR>1 && $2=="device"{print $1; exit}') ;; esac
        [ -z "$serial" ] && [ $p = up ] && "$adb" connect "$ip:5555" >/dev/null 2>&1 && serial=$ip:5555
        if [ -n "$serial" ] && [ "$("$adb" -s "$serial" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')" = 1 ]; then
            out=$dir/boot-evidence-$(date +%Y%m%d-%H%M%S).txt
            "$adb" -s "$serial" shell sh < "$dir/recovery-BhXwFm/read-phone.sh" > "$out" 2>&1
            say "Android boot completed on $serial, evidence saved to $out"
            saved=1
        fi
    fi
    sleep 1
done
