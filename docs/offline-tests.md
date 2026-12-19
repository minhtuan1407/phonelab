# Offline software checks

Run these checks from the repository root as an ordinary user on an isolated Linux machine. The tests need local servers and Unix sockets. They require no phone or external drives.

The examples assume Bash, Python 3.11 or later, Go 1.24 or later, a JDK 17 toolchain, PyYAML and common Linux utilities. Make the dependencies available before disconnecting the network. No command below downloads or installs a device image.

## Python

```sh
export PYTHONDONTWRITEBYTECODE=1
(cd vsmart-active-3 && python3 -m unittest discover -s services/tests)
```

The service tests create temporary files and use substitutes for Android and storage commands. The local DNS checks require the `dnsmasq` and `dig` executables in `PATH`.

## USB power trace

The tests use synthetic inputs and temporary files. They do not open a USB device.

```sh
(cd vsmart-active-3/services/usb-power-trace && GOPROXY=off GOTOOLCHAIN=local go test main.go main_test.go)
```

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
)
```

## Limits

These checks do not confirm battery health, disk integrity or recovery after power loss. Hardware probes, deployment scripts, boot changes and live acceptance tests are separate operations.
