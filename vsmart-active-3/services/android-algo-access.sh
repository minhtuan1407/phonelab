#!/system/bin/sh
# Called by the existing phone firewall guard, including after a VPN reconnect.
set -eu
address=10.77.0.12/32
peers=10.77.0.0/16
chain=VSMART_ALGO

ensure() {
    table=$1 action=$2 target=$3
    shift 3
    if iptables -w 5 -t "$table" -C "$target" "$@" 2>/dev/null; then return 0; else rc=$?; fi
    [ "$rc" -eq 1 ] || return "$rc"
    iptables -w 5 -t "$table" "$action" "$target" "$@"
}

# The TUN device number can change. Restrict every entry point to this VPN IP.
iptables -w 5 -S "$chain" >/dev/null 2>&1 || iptables -w 5 -N "$chain"
ensure filter -A "$chain" -j DROP
ensure filter -I "$chain" -s "$peers" -p tcp --dport 22 -j RETURN
# A goto lets a permitted packet return to Android's remaining INPUT rules.
ensure filter -I VSMART_SERVER -i tun+ -d "$address" -m conntrack --ctdir ORIGINAL -g "$chain"
# Only the camera uses this phone's VPN port 443.
if [ ! -f /data/vsmart-native/config/camera-paused ]; then
    ensure filter -I "$chain" -s "$peers" -p tcp --dport 18443 -m conntrack --ctorigdstport 443 -j RETURN
    ensure nat -A PREROUTING -i tun+ -s "$peers" -d "$address" -p tcp --dport 443 -j REDIRECT --to-ports 18443
fi

iface=$(ip -o -4 addr show | awk -v ip="$address" '$2 ~ /^tun[0-9]+$/ && $4 == ip {print $2; exit}')
if [ -n "$iface" ]; then
    # Wi-Fi can come up after WireGuard on a cold boot. Android still lists
    # the split route even when the kernel has lost the whole tunnel table.
    if routes=$(ip -4 route show table "$iface") && [ -z "$routes" ] &&
        dumpsys -t 4 connectivity | grep -F "InterfaceName: $iface " |
            grep -Fq -e " $peers -> 0.0.0.0 $iface," -e " $peers -> 0.0.0.0 $iface "; then
        ip -4 route add "$peers" dev "$iface" table "$iface"
    fi
    exit 0
fi
package=com.wireguard.android
[ "$(getprop sys.boot_completed)" = 1 ] && [ "$(getprop sys.user.0.ce_available)" = true ] || exit 0
[ "$(settings --user 0 get secure always_on_vpn_app)" = "$package" ] || exit 0

# Android 10 can leave the selected VPN service stopped after its process dies.
# Keep retries in RAM and let WireGuard restore its own saved tunnel selection.
umask 077
stamp=/dev/.vsmart-algo-retry
IFS=. read -r seconds rest < /proc/uptime
if [ -r "$stamp" ]; then
    read -r last < "$stamp" || last=0
    case "$last" in ''|*[!0-9]*) last=0 ;; esac
    [ "$((seconds - last))" -ge 60 ] || exit 0
fi
printf '%s\n' "$seconds" > "$stamp"
log -t VsmartServer 'Requesting WireGuard to restore the saved VPN tunnel'
cmd deviceidle tempwhitelist -u 0 -d 30000 "$package" >/dev/null
am startservice --user 0 -a android.net.VpnService -p "$package" >/dev/null
