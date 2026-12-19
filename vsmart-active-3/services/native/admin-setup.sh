#!/bin/sh
set -e
apk add --no-cache -q ntfs-3g ntfs-3g-progs
ntfs-3g --version 2>&1 | head -1

# Optional, one-time provisioning in the Alpine ARM64 admin root.
# No network install runs from the Android boot or mount path.
if [ "${1:-}" = --pool ]; then
    [ "$(uname -m)" = aarch64 ]
    apk add --no-cache -q ca-certificates exfatprogs fuse-exfat python3
    mkdir -p /usr/local/bin
    stage=$(mktemp -d /usr/local/bin/.mergerfs.XXXXXXXX)
    trap 'rm -f "$stage/archive.tgz" "$stage/mergerfs"; rmdir "$stage"' EXIT
    wget -O "$stage/archive.tgz" https://github.com/trapexit/mergerfs/releases/download/2.42.0/mergerfs-2.42.0-static-linux_arm64.tar.gz
    echo "da318afbf109f025a41e9be86de5ebbdfb879546abf4cb5176c8c15881b7cf05  $stage/archive.tgz" | sha256sum -c -
    tar -xzOf "$stage/archive.tgz" usr/local/bin/mergerfs > "$stage/mergerfs"
    echo "7a9005dae781267b56a53c91667a9e9b834afe333fb9a3a89614dcae94364aa2  $stage/mergerfs" | sha256sum -c -
    chmod 0755 "$stage/mergerfs"
    "$stage/mergerfs" -V
    mv "$stage/mergerfs" /usr/local/bin/mergerfs
fi
