#!/bin/sh
# Actual router kernel/TLS test in private PID/mount/network namespaces.
# No live interfaces, routes, firewall tables or services are changed.
set -eu
rules=${1:?path to candidate management.nft}
if [ "${2:-}" != isolated ]; then
    exec unshare --mount --pid --fork --net --ipc --uts --mount-proc "$0" "$rules" isolated
fi
[ "$$" = 1 ]
rules_data=$(cat "$rules")
mount --make-rprivate /
mount -t tmpfs -o mode=755,nosuid,nodev tmpfs /run
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp
printf '%s\n' "$rules_data" >/run/management-candidate.nft
rules=/run/management-candidate.nft
ip link set lo up
ip netns add ufi-https-client
ip netns add ufi-https-wan
ip link add usb0 type veth peer name client0
ip link set client0 netns ufi-https-client
ip addr add 192.168.71.1/24 dev usb0
ip link set usb0 up
ip -n ufi-https-client addr add 192.168.71.2/24 dev client0
ip -n ufi-https-client link set client0 up
ip -n ufi-https-client link set lo up
ip -n ufi-https-client route add default via 192.168.71.1
ip link add uplink0 type veth peer name wan0
ip link set wan0 netns ufi-https-wan
ip addr add 198.18.0.1/30 dev uplink0
ip link set uplink0 up
ip -n ufi-https-wan addr add 198.18.0.2/30 dev wan0
ip -n ufi-https-wan link set wan0 up
ip -n ufi-https-wan link set lo up
ip -n ufi-https-wan route add default via 198.18.0.1
sysctl -q -w net.ipv4.ip_forward=1
nft -c -f "$rules"
nft -f "$rules"
nft -f "$rules"
/usr/local/lib/ufi-router/web-sandbox >/run/https-web.log 2>&1 &
web_pid=$!
printf '#!/bin/sh\nprintf "HTTP/1.0 200 OK\\r\\nContent-Length: 3\\r\\n\\r\\nWAN"\n' >/run/wan-response
chmod 755 /run/wan-response
# BusyBox nc prints "punt!" when intentionally terminated during cleanup.
ip netns exec ufi-https-wan nc -lk -p 443 -e /run/wan-response 2>/run/wan-server.log &
wan_pid=$!
ip netns exec ufi-https-wan nc -lk -p 80 -e /run/wan-response 2>/run/wan-http.log &
wan_http_pid=$!
cleanup() {
    kill "$web_pid" "$wan_pid" "$wan_http_pid" 2>/dev/null || true
    wait "$web_pid" 2>/dev/null || true
    wait "$wan_pid" 2>/dev/null || true
    wait "$wan_http_pid" 2>/dev/null || true
}
trap cleanup EXIT
ready=no
for n in $(seq 1 20); do
    if curl --noproxy '*' -fsS --cacert /etc/ufi-router/ca.crt https://127.0.0.1:8443/ -o /dev/null 2>/dev/null; then ready=yes; break; fi
    sleep 1
done
[ "$ready" = yes ] || { cat /run/https-web.log; exit 1; }
curl --noproxy '*' -fsS --cacert /etc/ufi-router/ca.crt https://127.0.0.1/ -o /dev/null
ip netns exec ufi-https-client curl --noproxy '*' -fsS --cacert /etc/ufi-router/ca.crt https://192.168.71.1/ -o /dev/null
headers=$(ip netns exec ufi-https-client curl --noproxy '*' -sS --max-time 3 -D - http://192.168.71.1/ -o /dev/null)
printf '%s\n' "$headers" | grep -q '^HTTP/1.1 308 '
printf '%s\n' "$headers" | grep -q '^Location: https://192.168.71.1/'
ip netns exec ufi-https-client curl --noproxy '*' -fLsS --max-time 5 --cacert /etc/ufi-router/ca.crt http://192.168.71.1/ -o /dev/null
# A client's upstream HTTPS port must not be captured by the local dashboard.
if [ "$(ip netns exec ufi-https-client curl --noproxy '*' -fsS --max-time 3 http://198.18.0.2:443/)" != WAN ]; then
    cat /run/wan-server.log >&2
    exit 1
fi
[ "$(ip netns exec ufi-https-client curl --noproxy '*' -fsS --max-time 3 http://198.18.0.2/)" = WAN ]
if ip netns exec ufi-https-wan curl --noproxy '*' -fsS --max-time 1 http://198.18.0.1:443/ -o /dev/null 2>/dev/null; then
    printf 'FAIL: non-management interface reached port 443\n' >&2
    exit 1
fi
for port in 80 8080; do
    if ip netns exec ufi-https-wan curl --noproxy '*' -sS --max-time 1 "http://198.18.0.1:$port/" -o /dev/null 2>/dev/null; then
        printf 'FAIL: non-management interface reached port %s\n' "$port" >&2
        exit 1
    fi
done
nft list chain inet ufi_management input | grep -Eq 'tcp dport 443 counter packets [1-9][0-9]* .*drop'
printf 'HTTP redirect on 80, real TLS on 443, legacy access, upstream forwarding, WAN filtering and idempotent reload passed.\n'
