#!/system/bin/sh
# Download the official arm64 images at pinned digests and unpack each into
# /data/vsmart-native/rootfs/<name>. crane verifies every blob digest.
set -u
umask 022
R=/data/vsmart-native
B=/data/adb/magisk/busybox
log=$R/fetch.log
# A Linux Go build does not know Android's CA store; point it there.
export SSL_CERT_DIR=/system/etc/security/cacerts
fetch() { # name ref
    name=$1 ref=$2 dir=$R/rootfs/$1
    [ -f "$dir/.vsmart-ref" ] && [ "$(cat "$dir/.vsmart-ref")" = "$ref" ] && { echo "$name: already present"; return 0; }
    rm -rf "$dir.new"; mkdir -p "$dir.new"
    echo "$name: fetching $(date +%T)"
    "$R/bin/crane" config --platform linux/arm64 "$ref" > "$R/rootfs/$name.config.json" || return 1
    if "$R/bin/crane" export --platform linux/arm64 "$ref" - | "$B" tar -x -C "$dir.new"; then
        echo "$ref" > "$dir.new/.vsmart-ref"
        rm -rf "$dir"; mv "$dir.new" "$dir"
        echo "$name: done $(date +%T) $("$B" du -sh "$dir" | cut -f1)"
    else
        echo "$name: FAILED $(date +%T)"; return 1
    fi
}
{
  mkdir -p "$R/rootfs"
  fetch valkey docker.io/valkey/valkey:9@sha256:418652cfb58ef879d4978c33553735d7147016032d5aefaa14c828e611eb9dfd
  fetch postgres ghcr.io/immich-app/postgres:14-vectorchord0.4.3-pgvectors0.2.0@sha256:bcf63357191b76a916ae5eb93464d65c07511da41e3bf7a8416db519b40b1c23
  fetch pihole docker.io/pihole/pihole:2026.10.1@sha256:30f803ad5dd60ff96cc0a63008a2e9271af481c1b0399a182192b2e91152c1f9
  fetch immich ghcr.io/immich-app/immich-server:v3.4.2@sha256:fc880c1bf665b4aab1e74c15e56ab871225989cd546536e6b77e771869af06bd
  echo "all finished $(date +%T)"
} >> "$log" 2>&1
