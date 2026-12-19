#!/system/bin/sh
# Install go-containerregistry's crane on the phone, verified by SHA-256.
set -eu
umask 077
R=/data/vsmart-native
B=/data/adb/magisk/busybox
url=https://github.com/google/go-containerregistry/releases/download/v0.22.1/go-containerregistry_Linux_arm64.tar.gz
want=898c0cff975f898a33e8c4580bdafb0e7c02c7faa33374e946762f97c4ab7110
mkdir -p "$R/bin" "$R/tmp"
cd "$R/tmp"
[ -s crane.tgz ] || "$B" wget -q -O crane.tgz "$url" 2>/dev/null
have=$("$B" sha256sum crane.tgz | cut -d' ' -f1)
[ "$have" = "$want" ] || { echo "checksum mismatch: $have"; rm -f crane.tgz; exit 1; }
"$B" tar xzf crane.tgz crane
mv crane "$R/bin/crane"
chmod 700 "$R/bin/crane"
rm crane.tgz
"$R/bin/crane" version
