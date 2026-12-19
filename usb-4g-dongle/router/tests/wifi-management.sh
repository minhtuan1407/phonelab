#!/bin/sh
# Exercise actual nftables in private namespaces, never the live Wi-Fi radio.
set -eu
rules=${1:?candidate management.nft}
routerd=${2:?candidate routerd binary}
if [ "${3:-}" != isolated ]; then
    exec unshare --mount --pid --fork --net --ipc --uts --mount-proc "$0" "$rules" "$routerd" isolated
fi
[ "$$" = 1 ]
mount --make-rprivate /
mount -t tmpfs -o mode=755,nosuid,nodev tmpfs /run
ip link set lo up
ip netns add ufi-wifi-peer
ip netns add ufi-wifi-wan
ip link add wlan0 type veth peer name peer0
ip link set peer0 netns ufi-wifi-peer
ip addr add 192.0.2.1/24 dev wlan0
ip link set wlan0 up
ip -n ufi-wifi-peer addr add 192.0.2.2/24 dev peer0
ip -n ufi-wifi-peer link set peer0 up
ip -n ufi-wifi-peer link set lo up
ip -n ufi-wifi-peer route add default via 192.0.2.1
ip link add uplink0 type veth peer name wan0
ip link set wan0 netns ufi-wifi-wan
ip addr add 198.18.0.1/30 dev uplink0
ip link set uplink0 up
ip -n ufi-wifi-wan addr add 198.18.0.2/30 dev wan0
ip -n ufi-wifi-wan addr add 192.168.72.1/32 dev wan0
ip -n ufi-wifi-wan link set wan0 up
ip -n ufi-wifi-wan link set lo up
ip -n ufi-wifi-wan route add default via 198.18.0.1
ip route add 192.168.72.1/32 via 198.18.0.2
sysctl -q -w net.ipv4.ip_forward=1
nft -f "$rules"
"$routerd" management-addresses
printf '#!/bin/sh\nprintf "HTTP/1.0 200 OK\\r\\nContent-Length: 5\\r\\n\\r\\nLOCAL"\n' >/run/local-response
printf '#!/bin/sh\nprintf "HTTP/1.0 200 OK\\r\\nContent-Length: 3\\r\\n\\r\\nWAN"\n' >/run/wan-response
chmod 755 /run/local-response /run/wan-response
nc -lk -p 8443 -e /run/local-response 2>/run/local.log &
local_pid=$!
nc -lk -p 8080 -e /run/local-response 2>/run/local-http.log &
local_http_pid=$!
ip netns exec ufi-wifi-wan nc -lk -p 443 -e /run/wan-response 2>/run/wan.log &
wan_pid=$!
ip netns exec ufi-wifi-wan nc -lk -p 80 -e /run/wan-response 2>/run/wan-http.log &
wan_http_pid=$!
cleanup(){
    kill "$local_pid" "$local_http_pid" "$wan_pid" "$wan_http_pid" 2>/dev/null || true
    for pid in "$local_pid" "$local_http_pid" "$wan_pid" "$wan_http_pid"; do wait "$pid" 2>/dev/null || true; done
}
trap cleanup EXIT
sleep 1
[ "$(ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 3 http://192.0.2.1:443/)" = LOCAL ]
[ "$(ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 3 http://192.0.2.1/)" = LOCAL ]
[ "$(ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 3 http://192.168.72.1:443/)" = WAN ]
[ "$(ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 3 http://192.168.72.1/)" = WAN ]
[ "$(curl --noproxy '*' -fsS --max-time 3 http://192.168.72.1:443/)" = WAN ]
[ "$(curl --noproxy '*' -fsS --max-time 3 http://192.168.72.1/)" = WAN ]
# Reloads preserve the current address set, then a DHCP change replaces it.
nft -f "$rules"
[ "$(ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 3 http://192.0.2.1:443/)" = LOCAL ]
ip addr del 192.0.2.1/24 dev wlan0
ip addr add 192.0.2.9/24 dev wlan0
"$routerd" management-addresses
[ "$(ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 3 http://192.0.2.9:443/)" = LOCAL ]
[ "$(ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 3 http://192.0.2.9/)" = LOCAL ]
"$routerd" management-addresses clear
if ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 1 http://192.0.2.9:443/ >/dev/null 2>&1; then exit 1; fi
if ip netns exec ufi-wifi-peer curl --noproxy '*' -fsS --max-time 1 http://192.0.2.9/ >/dev/null 2>&1; then exit 1; fi
printf 'Wi-Fi DHCP management on 80/443, changed address, upstream web access, reload and down cleanup passed.\n'
