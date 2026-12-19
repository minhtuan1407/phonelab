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
javac --release 8 -d "$stage/tests" "$src/ScreenPolicy.java" "$src/ScreenPolicyTest.java"
java -ea -cp "$stage/tests" ScreenPolicyTest
javac --release 8 -cp "$platform" -d "$stage/device" "$src/ScreenPolicy.java" "$src/ScreenOff.java"
"$d8" --min-api 29 --lib "$platform" --output "$stage/screen.jar" "$stage/device/"*.class
cp "$stage/screen.jar" "$out"
