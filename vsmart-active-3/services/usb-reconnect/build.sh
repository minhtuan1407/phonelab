#!/bin/sh
set -eu
src=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
cache="$src/../../cache/android-build"
JAVA_HOME=${JAVA_HOME:-"$cache/jdk"}
export JAVA_HOME
PATH="$JAVA_HOME/bin:$PATH"
export PATH
platform=${ANDROID_JAR:-"$cache/platform/android.jar"}
d8=${D8:-"$cache/tools/d8"}
out=${1:?Supply the output jar path}
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/tests" "$stage/device" "$(dirname -- "$out")"
javac --release 8 -d "$stage/tests" "$src/DiskPolicy.java" "$src/DiskPolicyTest.java"
java -ea -cp "$stage/tests" DiskPolicyTest
javac --release 8 -cp "$platform" -d "$stage/device" "$src/DiskPolicy.java" "$src/UsbReconnect.java"
"$d8" --min-api 29 --lib "$platform" --output "$stage/reconnect.jar" "$stage/device/"*.class
cp "$stage/reconnect.jar" "$out"
