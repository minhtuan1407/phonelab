#!/bin/sh
# Run the cross-built control test binary on a disposable 64 KiB filesystem.
set -eu
test "$(id -u)" = 0
test "$#" = 1
test -x "$1"
ufi_quota_dir=$(mktemp -d /var/lib/ufi-router-quota.XXXXXX)
trap 'umount "$ufi_quota_dir" 2>/dev/null || true; rmdir "$ufi_quota_dir"' EXIT HUP INT TERM
mount -t tmpfs -o size=64k,mode=0700 tmpfs "$ufi_quota_dir"
UFI_CONTROL_TEST_FS="$ufi_quota_dir" "$1" -test.run TestRealStoreENOSPCPreservesCheckpoint -test.v
