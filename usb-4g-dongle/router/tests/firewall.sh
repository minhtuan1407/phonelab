#!/bin/sh
# Run only on the identified router as root. No cellular connection required.
set -eu
test "$(id -u)" = 0
test -x /bin/nc.openbsd
tr '\000' '\n' < /proc/device-tree/compatible | grep -qx 'thwc,ufi001c'
nft list table inet ufi_management >/dev/null
test ! -e /run/netns/ufi-firewall-test
! ip link show ufi-fw0 >/dev/null 2>&1
cleanup() {
    ip link delete ufi-fw0 2>/dev/null || true
    ip netns delete ufi-firewall-test 2>/dev/null || true
}
trap cleanup EXIT HUP INT TERM
ip netns add ufi-firewall-test
ip link add ufi-fw0 type veth peer name ufi-peer0
ip link set ufi-peer0 netns ufi-firewall-test
ip address add 198.18.0.1/30 dev ufi-fw0
ip -6 address add fd55:5546:4900::1/64 dev ufi-fw0 nodad
ip link set ufi-fw0 up
ip -n ufi-firewall-test address add 198.18.0.2/30 dev ufi-peer0
ip -n ufi-firewall-test -6 address add fd55:5546:4900::2/64 dev ufi-peer0 nodad
ip -n ufi-firewall-test link set lo up
ip -n ufi-firewall-test link set ufi-peer0 up
for target in 198.18.0.1 fd55:5546:4900::1; do
    for port in 22 443 8443; do
        if ip netns exec ufi-firewall-test /bin/nc.openbsd -n -z -w 1 "$target" "$port"; then
            echo 'FAIL: administration was reachable from a non-management interface.' >&2
            exit 1
        fi
    done
done
# Packet counters must also increase. The caller compares before/after JSON.
nft -j list table inet ufi_management
