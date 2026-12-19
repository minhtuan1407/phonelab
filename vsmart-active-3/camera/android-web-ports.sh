#!/system/bin/sh
# Podroid forwards high ports. Map the home Wi-Fi web ports and apply the
# optional VPN and device rules without flushing Android's NAT table.
set -eu
ensure_rule() {
    chain=$1
    shift
    if iptables -w 5 -t nat -C "$chain" "$@" 2>/dev/null; then return 0; else rc=$?; fi
    [ "$rc" -eq 1 ] || return "$rc"
    iptables -w 5 -t nat -A "$chain" "$@"
}
config=/data/vsmart-native/config
if [ ! -f "$config/camera-paused" ] || [ ! -f "$config/immich-paused" ]; then
    for public in 80 443; do
        case "$public" in 80) internal=18080 ;; 443) internal=18443 ;; esac
        ensure_rule PREROUTING -i wlan0 -s 192.168.50.0/24 -d 192.168.50.55/32 -p tcp --dport "$public" -j REDIRECT --to-ports "$internal"
        ensure_rule OUTPUT -d 192.168.50.55/32 -p tcp --dport "$public" -j REDIRECT --to-ports "$internal"
    done
fi
vpn_rules=/data/adb/vsmart-server/algo-access.sh
if [ -x "$vpn_rules" ]; then
    /system/bin/sh "$vpn_rules" || log -t VsmartServer 'Algo VPN repair failed; will retry'
fi
device_rules=/data/adb/vsmart-server/camera-device-rules.sh
if [ -x "$device_rules" ]; then
    /system/bin/sh "$device_rules"
fi
