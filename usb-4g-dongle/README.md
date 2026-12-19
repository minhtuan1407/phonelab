# A USB 4G dongle as a Linux router

This project runs a local HTTPS dashboard on a UFI003_MB_V02 dongle with a Qualcomm MSM8916 processor. The reference device runs Alpine Linux 3.24.4 on ARM64 with BusyBox and OpenRC. It has about 317 MiB of memory available to Linux.

The dashboard provides cellular and Wi-Fi controls, data allowance tracking, status, logs, configuration and an administrator terminal. It works on a local connection even if cellular data is down. Features that use an external provider need their own connection and credentials.

## How the pieces fit

```text
USB management client ---- usb0 ----+
                                    +-- management firewall --> HTTPS dashboard
Wi-Fi client ------------- wlan0 ---+                              |
                                    |                       local sockets
                                    |                              |
                                    |                       control helper
                                    |                              |
                                    +-- NetworkManager ------ cellular modem
```

The example uses `192.168.71.1` for USB management and `192.168.72.0/24` for the hotspot. The [firewall](router/deploy/management.nft) maps local web requests to the unprivileged listeners on ports 8080 and 8443. The web process and privileged helpers have separate responsibilities.

| Area | Start here |
| --- | --- |
| Dashboard and session handling | [Browser files](router/web/) · [HTTP handlers](router/internal/httpapi/) |
| Router commands, connection checks and allowance | [Control service](router/internal/control/) |
| System data and hardware lights | [Platform](router/internal/platform/) · [LED status](router/internal/ledstatus/) |
| Process startup | [routerd](router/cmd/routerd/) · [OpenRC definitions](router/deploy/openrc/) |
| Boot layout and rollback logic | [Boot controller](router/internal/bootroot/) · [Alpine init](router/cmd/alpine-init/) |
| Host tools | [USB access](tools/usb_access.py) · [Backup comparison](tools/verify_backup.py) |

## Build the router without a device

From the repository root, run the following commands on Linux with Go 1.24 or later and cached dependencies.

```sh
cd usb-4g-dongle/router
out=$(mktemp -d)
GOPROXY=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$out/" ./cmd/...
ls "$out"
```

The command builds the programs in a temporary directory. It does not install them. See the [offline checks](../docs/offline-tests.md) for Go, JavaScript and Python tests. The [terminal assets](router/web/vendor/) include the upstream licenses and checksums.

## Before adapting this project

- Confirm the board marking and actual partition layout. Similar enclosures can contain different boards.
- Keep two independently verified reads of the original storage before a write. The [backup tool](tools/verify_backup.py) compares dumps. The [read filter](tools/readonly_firehose.py) checks host commands and cannot establish whether a loader is safe.
- Treat the partition IDs, USB serial and locally administered MAC addresses as examples. The staged Alpine migration assumes an existing Linux installation. A retail dongle needs its own recovery plan.
- Supply your own credentials, SSH keys, certificates and management configuration. A dashboard terminal can control the device. Restrict access to trusted administrators.

## Optional integrations

The router can run without the optional assistant. The [ZeroClaw template](zeroclaw/config.toml) limits each role to reading files in its workspace. Its Telegram channel and memory server are disabled in the template. The service launchers can enable integrations when an operator supplies private configuration.

Provider calls can send data outside the device. Keep the optional services off until you review their startup files, workspace and access rules. The project excludes personal workspaces, account grants, provider keys and chat history.
