#!/bin/sh
# Runs inside the debian:bookworm-slim chroot (same glibc as the Postgres image).
set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends gcc libc6-dev >/dev/null
gcc -O2 -Wall -shared -fPIC -o /src/libsysvshm.so /src/sysvshm-shim.c
echo "built $(wc -c < /src/libsysvshm.so) bytes"
