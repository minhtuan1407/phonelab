#!/bin/sh
# Native sandbox lifecycle regression, entirely inside private namespaces.
set -eu
sandbox=${1:?absolute path to candidate web-sandbox}
if [ "${2:-}" != isolated ]; then
    exec unshare --mount --pid --fork --net --ipc --uts --mount-proc "$0" "$sandbox" isolated
fi
[ "$$" = 1 ]
candidate=$(cat "$sandbox")
mount --make-rprivate /
mount -t tmpfs -o mode=755,nosuid,nodev tmpfs /run
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp
printf '%s\n' "$candidate" >/run/web-sandbox
chmod 755 /run/web-sandbox
ip link set lo up
web_pid=
cleanup() {
    if [ -n "$web_pid" ]; then
        kill "$web_pid" 2>/dev/null || true
        wait "$web_pid" 2>/dev/null || true
    fi
}
trap cleanup EXIT
for cycle in 1 2; do
    /run/web-sandbox >/run/web.log 2>&1 &
    web_pid=$!
    ready=no
    for n in $(seq 1 15); do
        if curl --noproxy '*' -fsS --cacert /etc/ufi-router/ca.crt https://127.0.0.1:8443/ -o /dev/null 2>/dev/null &&
            curl --noproxy '*' -fsS --max-time 1 http://127.0.0.1:8080/ -o /dev/null 2>/dev/null; then
            ready=yes
            break
        fi
        sleep 1
    done
    [ "$ready" = yes ] || { cat /run/web.log >&2; exit 1; }
    kill -TERM "$web_pid"
    wait "$web_pid" 2>/dev/null || true
    web_pid=
    stopped=no
    for n in $(seq 1 5); do
        if ! curl --noproxy '*' -fsS --max-time 1 --cacert /etc/ufi-router/ca.crt https://127.0.0.1:8443/ -o /dev/null 2>/dev/null &&
            ! curl --noproxy '*' -fsS --max-time 1 http://127.0.0.1:8080/ -o /dev/null 2>/dev/null; then
            stopped=yes
            break
        fi
        sleep 1
    done
    if [ "$stopped" != yes ]; then
        printf 'FAIL: old web listener survived sandbox stop in cycle %s.\n' "$cycle" >&2
        exit 1
    fi
done
printf 'Two native sandbox stop/start cycles released both HTTP and HTTPS listeners.\n'
