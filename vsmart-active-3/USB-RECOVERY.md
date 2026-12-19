# When a USB drive reconnects

A working login page can hide a storage failure. In our case, Android stayed up and found both drives again. The old NTFS mounts still pointed to devices that had disappeared. The API answered a ping while file operations failed.

The [startup controller](services/native/immich343-boot.sh) can keep a [USB monitor](services/native/immich343-reconnect.sh) running after a successful start. It uses the same [disk and service checks](services/native/immich343-runtime.sh) as startup. It runs on the phone. The workstation can disconnect.

## Check the current state

Use a privileged Android shell in the system mount namespace.

```sh
sh /data/vsmart-native/bin/immich343-boot.sh status
```

Read the boot ID first. `online complete` describes startup. Check the separate USB line for later events.

| USB recovery state | What to do |
| --- | --- |
| `watching` | The monitor recorded a healthy pair. Check for a missing-monitor warning on the next line. |
| `recovering maintenance` or `recovering stop` | Pause client backups. Let requests drain. Keep the hardware connected. |
| `waiting settling` | Leave both disks and power connected. The phone needs five continuous minutes of stable conditions. |
| `recovering` with a disk or service step | Wait for the checks to finish. They take additional time. |
| `review` or an unfinished attempt | Keep uploads paused. Inspect the recorded stage and logs. Preserve any incomplete files. |
| `stopped operator`, no USB line or a missing-monitor warning | Automatic recovery is inactive or unconfirmed. Check the opt-in file, holds and process state. |

From the administration SSH shell, read `/native/immich343-20261218/run/immich-reconnect.state` and `logs/reconnect.log` in the same release. These are private records. A saved state alone cannot prove that the monitor is alive.

## What happens after a disconnect

1. Every ten seconds the monitor compares the kernel device paths and inode numbers with those saved for the mounted drives. It also checks the partition nodes. It leaves media files alone. A second observation one second later confirms a change.
2. The controller records an incomplete recovery on internal storage and asks Caddy to return HTTP 503. It waits for API connections to close. It checks for writable media handles and confirms the app process identity before requesting a normal stop. PostgreSQL and Valkey stay on the phone.
3. The controller waits for stable power, USB host mode, Wi-Fi, the VPN route and two unchanged devices. A new disconnect or a long gap restarts the five-minute wait. It checks for pending disk operations and verifies the old mount identities before normal unmounts.
4. The controller identifies the disks again. USB letters can change. Model, geometry, NTFS serial and a private marker identify each member. Both disks must pass read-only NTFS checks. Each catalog original must occur on exactly one drive. The checker compares sizes when available. It does not read image or video contents.
5. Only after those checks pass can both disks become writable. The controller rebuilds the mergerfs pool, verifies its capacity, checks both markers and starts the API and worker privately. It checks the API response, anonymous access rejection and the pool again. It then restores HTTPS access and watches the new devices.

A busy mount, an active media writer or a failed check requires review. A missing drive can leave the controller waiting. A stalled device that keeps the same identity may need manual attention. The monitor cannot correct a power fault. It never resets USB, forces an unmount, repairs NTFS or starts a one-drive pool.

## Enable or pause recovery

This is an optional feature for an already provisioned two-drive installation. Adapt and review the device-specific settings in the controller and runtime first.

- Install `immich343-reconnect.sh` beside `immich343-boot.sh` and `immich343-runtime.sh` in `/data/vsmart-native/bin`. Keep all three root-owned. The controller sources the helper. Do not run the helper by itself.
- In `/data/vsmart-native/immich343-20261218`, review both Caddy profiles under `root/edge/etc/caddy/`. The maintenance profile `hold05.Caddyfile` must close both routes with HTTP 503. The live profile `direct05.Caddyfile` must restore the approved routes and require sign-in for private data. They must use the same private Caddy administration socket.
- Put the two reviewed SHA-256 digests in `private/reconnect.sha256`. Use one line, maintenance digest first, one space, then the live digest. Keep the file root-owned with mode `0600`. The live digest must also agree with the startup configuration. Never publish this file.
- The next successful boot starts the monitor automatically. The `watch` action attaches only to a known healthy, already running controller session. Confirm the current boot, launch record, app process and pool first. Do not use it to clear an incident.
- Before planned maintenance, set `.boot-paused` in the release directory. Confirm the monitor has stopped before normal shutdown. A hold does not eject a disk or stop a running API. To opt out of monitoring only, keep the digest file outside its active path. Removing a hold does not restart a stopped monitor.

The controller preserves `run/boot-incomplete/` on failure. Do not remove it to force a retry. Review the failure before restarting. Never unplug a disk to test this feature on a live library.

## What we verified

The original incident required a supervised recovery. We checked the running monitor on the restored phone. We simulated later disconnects, reused device names, reversed drive order, busy mounts, power dips and failed checks with [offline tests](services/tests/test_immich343_reconnect.py). We did not interrupt the live disks to test the new code.

The two drives provide combined capacity. Each original normally lives on one drive. Keep an independent backup.
