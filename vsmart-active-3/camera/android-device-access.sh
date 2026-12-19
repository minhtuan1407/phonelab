#!/system/bin/sh
# Magisk service.d entry. Ask Android which enrolled device opened a camera TLS connection.
set -efu
umask 077
state=/data/adb/vsmart-server
bb=/data/adb/magisk/busybox
token_file=/data/user_de/0/net.homelab.vsmartcamera/files/bridge.token

case "${1:-boot}" in
    boot)
        [ "$(getprop ro.product.device)" = coconut ] || exit 1
        "$bb" setsid /system/bin/sh "$0" lock </dev/null >/dev/null 2>&1 &
        exit 0 ;;
    lock)
        mkdir -p "$state"
        exec "$bb" flock -n "$state/camera-access.lock" /system/bin/sh "$0" watch ;;
    watch)
        [ "$(getprop ro.product.device)" = coconut ] || exit 1
        stopping=0
        listener=''
        stop_listener() {
            stopping=1
            [ -z "$listener" ] || kill "$listener" 2>/dev/null || true
        }
        trap stop_listener HUP INT TERM
        while [ "$stopping" = 0 ]; do
            "$bb" tcpsvd -c 4 127.0.0.1 18766 "$bb" timeout -s KILL 4 /system/bin/sh "$0" lookup &
            listener=$!
            # A stop can arrive between the fork and assignment of its PID.
            [ "$stopping" = 0 ] || stop_listener
            wait "$listener" || true
            if [ "$stopping" != 0 ]; then
                wait "$listener" 2>/dev/null || true
                break
            fi
            listener=''
            sleep 1
        done
        exit 0 ;;
    lookup) ;;
    *) exit 2 ;;
esac

reply() { printf '%s %s\n%s' "$1" "${#2}" "$2"; exit 0; }
deny() { reply 403 '{"error":"Access denied"}'; }
bad_request() { reply 400 '{"error":"Invalid request"}'; }
no_role() { reply 200 '{"role":"none"}'; }

newline='
'
wire=''
while :; do
    # One dd input block accepts a short read without waiting for more bytes.
    # A valid request fits in 98 bytes, including both terminating newlines.
    remaining=$((99 - ${#wire}))
    [ "$remaining" -gt 0 ] || bad_request
    chunk=$(
        "$bb" timeout -s KILL 2 "$bb" dd bs="$remaining" count=1 2>/dev/null |
            LC_ALL=C "$bb" tr -c 'A-Za-z0-9. \012' '?'
        printf '.'
    )
    # Preserve newlines and replace non-protocol bytes before shell substitution.
    chunk=${chunk%.}
    [ -n "$chunk" ] || bad_request
    wire=$wire$chunk
    case "$wire" in *"$newline"*"$newline"*) break ;; esac
done
case "$wire" in *"$newline") wire=${wire%"$newline"} ;; *) bad_request ;; esac
auth=${wire%%"$newline"*}
[ "$wire" != "$auth" ] || bad_request
command=${wire#*"$newline"}

size=$("$bb" stat -c %s "$token_file" 2>/dev/null) || deny
case "$size" in 64|65) ;; *) deny ;; esac
token=$(LC_ALL=C "$bb" tr -c '0-9a-f\012' '?' <"$token_file") || deny
case "$token" in *[!0-9a-f]*) deny ;; esac
[ "${#token}" = 64 ] && [ "$auth" = "TOKEN $token" ] || deny
unset auth token wire

# SLOT only rechecks the enrollment behind an existing browser credential.
# PAIR must additionally pass the same live connection checks as PEER.
# The identity never goes to the browser.
record() {
    row=$("$bb" awk -v slot="$1" -v addr="$2" '
        (addr != "" && $2 == addr) || (addr == "" && NR == slot) {print NR,$1,$2}
    ' "$state/camera-devices" 2>/dev/null) || no_role
    set -- $row
    [ "$#" = 3 ] || no_role
    case "$1" in 1|2|3) ;; *) no_role ;; esac
    case "$2" in user|admin) ;; *) no_role ;; esac
    role=$(/system/bin/sh "$state/camera-device-rules.sh" role "$3" 2>/dev/null) || no_role
    [ "$role" = "$2" ] || no_role
    [ -z "${marked:-}" ] || [ "$marked" = "$role" ] || no_role
    reply 200 "$(printf '{"role":"%s","slot":"%s","address":"%s"}' "$role" "$1" "$3")"
}

set -- $command
case "$command" in
    "SLOT "[123]) record "$2" "" ;;
    "PEER "*|"PAIR "*) ;;
    *) bad_request ;;
esac
[ "$#" = 3 ] && [ "$command" = "$1 $2 $3" ] || bad_request
verb=$1
peer=$2
port=$3
"$bb" awk -v ip="$peer" -v port="$port" 'BEGIN {
    if (split(ip, a, "[.]") != 4 || port !~ /^[1-9][0-9]*$/ || length(port) > 5 || port+0 > 65535) exit 1
    for (i = 1; i <= 4; i++)
        if (a[i] !~ /^(0|[1-9][0-9]*)$/ || length(a[i]) > 3 || a[i]+0 > 255) exit 1
}' || bad_request

case "$peer" in
    192.168.50.0|192.168.50.1|192.168.50.55|192.168.50.255) no_role ;;
    192.168.50.*) ;;
    *) no_role ;;
esac

marked=$("$bb" awk -v peer="$peer" -v port="$port" '
    $1 == "ipv4" && $2 == "2" && $3 == "tcp" && $4 == "6" && $6 == "ESTABLISHED" &&
    $7 == "src=" peer && $8 == "dst=192.168.50.55" && $9 == "sport=" port && $10 == "dport=443" {
        rows++
        replies = marks = 0
        for (i = 11; i <= NF; i++) {
            if ($i ~ /^src=/) {
                replies++
                if ($i != "src=192.168.50.55" || $(i+1) != "dst=" peer ||
                    $(i+2) != "sport=18443" || $(i+3) != "dport=" port) invalid = 1
                i += 3
            } else if ($i ~ /^(dst|sport|dport)=/) invalid = 1
            else if ($i ~ /^mark=/) {
                marks++
                value = substr($i, 6)
                if (value !~ /^[0-9]+$/ || length(value) > 10 || value+0 > 4294967295) invalid = 1
                bits = int((value+0) / 268435456) % 4
            }
        }
        if (replies != 1 || marks != 1) invalid = 1
    }
    END {
        if (rows == 1 && !invalid && bits == 1) print "user"
        else if (rows == 1 && !invalid && bits == 2) print "admin"
    }' /proc/net/nf_conntrack 2>/dev/null) || no_role
[ -n "$marked" ] || no_role

mac=$("$bb" awk -v peer="$peer" '
    $1 == peer && $6 == "wlan0" {
        rows++
        if (NF == 6 && $2 == "0x1" && ($3 == "0x2" || $3 == "0x6")) mac = tolower($4)
    }
    END { if (rows == 1 && length(mac) == 17) print mac }' /proc/net/arp 2>/dev/null) || no_role
[ -n "$mac" ] || no_role
[ "$verb" != PAIR ] || record "" "$mac"
allowed=$(/system/bin/sh "$state/camera-device-rules.sh" role "$mac" 2>/dev/null) || no_role
[ "$allowed" = "$marked" ] || no_role
reply 200 "{\"role\":\"$allowed\"}"
