# Offline software checks

Run these checks from the repository root as an ordinary user on Linux. No phone, USB modem or disk is required. Use an isolated test machine. Local servers and Unix sockets must work.

The examples assume Bash, Python 3.11 or later, Go 1.24 or later, Node.js 22 or later, a JDK 17 toolchain and common Linux utilities. Make the dependencies available before disconnecting the network. No command below downloads or installs a device image.

## Python

```sh
export PYTHONDONTWRITEBYTECODE=1
(cd vsmart-active-3 && python3 -m unittest discover -s services/tests)
(cd vsmart-active-3 && python3 -m unittest discover -s camera/tests)
(cd usb-4g-dongle && python3 -m unittest discover -s tests)
```

The service tests create temporary files and use substitutes for Android and storage commands. An optional ZeroClaw test needs a local ARM64 executable and QEMU. The source tree omits that executable.

## Go and router dashboard

Cache the Go modules listed in the two `go.sum` files first. Use a short temporary directory name. Linux limits the length of Unix socket paths.

```sh
export GOPROXY=off GOTOOLCHAIN=local
(cd usb-4g-dongle/router && go test -race -count=1 ./...)
(cd vsmart-active-3/camera/web && go test -race -count=1 ./...)
(cd vsmart-active-3/services/usb-power-trace && go test main.go main_test.go)
(cd usb-4g-dongle/router && node --test tests/*.test.mjs)
```

The race detector needs a supported host and a C compiler. Keep the privileged boot integration flags unset. The normal suite skips those checks.

## Portable Java policies

```bash
(
  set -e
  cd vsmart-active-3
  classes=$(mktemp -d)
  javac -d "$classes" services/screen-off/ScreenPolicy{,Test}.java \
    services/usb-reconnect/DiskPolicy{,Test}.java
  java -ea -cp "$classes" ScreenPolicyTest
  java -ea -cp "$classes" DiskPolicyTest
  javac -d "$classes" -sourcepath camera/android/src \
    camera/android/test/net/homelab/vsmartcamera/*.java
  for test in camera/android/test/net/homelab/vsmartcamera/*Test.java
  do
    java -ea -cp "$classes" "net.homelab.vsmartcamera.$(basename "$test" .java)"
  done
)
```

## Browser checks

Use the Playwright Core version in the [lockfile](../vsmart-active-3/camera/ui-tests/package-lock.json). Install compatible browsers on the test machine in advance. Set `CHROME_BIN` if Chrome is outside the standard location.

```sh
(cd vsmart-active-3/camera/ui-tests && node --test --test-concurrency=1 *.test.cjs)
(cd vsmart-active-3/camera/web && CAMERA_BROWSER_TEST=1 GOPROXY=off go test -race -count=1 ./...)
```

The tests use local fixtures, generated audio and a simulated camera. Some browsers report offline status when only loopback exists. In a network namespace, an isolated dummy interface can provide online status without a route to the internet. Firefox also needs an audio output device. A virtual audio sink is sufficient.

## Limits

These checks do not confirm battery health, disk integrity, cellular coverage or recovery after power loss. Hardware probes, deployment scripts, boot changes and live acceptance tests are separate operations.
