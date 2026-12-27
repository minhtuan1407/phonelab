# When a USB drive stalls or reconnects

A working login page can hide a storage failure. We saw two different faults. Once, Android found the disks again, but Immich still had the old mounts. Another time, four reads stopped on the WD Black. The drive stayed visible. A check for a new device name would have missed both problems.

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
| `watching https-review` | Check the home HTTPS listener and the Caddy logs. Disk monitoring continues. |
| `watching https-restored` | The local HTTPS listener is back. Check the client connection. |
| `recovering maintenance` or `recovering stop` | Pause client backups. Let requests drain. Keep the hardware connected. |
| `recovering isolate` or `recovering black-port` | Leave both drives and power connected. The controller is protecting the Blue or checking the Black's data port. |
| `waiting rejoin` | The Black must return as a new device. The controller will not issue a second USB command. |
| `waiting settling` | Leave both disks and power connected. The phone needs five continuous minutes of stable conditions. |
| `recovering` with a disk or service step | Wait for the checks to finish. They take additional time. |
| `review` or an unfinished attempt | Keep uploads paused. Inspect the recorded stage and logs. Preserve any incomplete files. |
| `stopped operator`, no USB line or a missing-monitor warning | Automatic recovery is inactive or unconfirmed. Check the opt-in file, holds and process state. |

From the administration SSH shell, read `/native/immich343-20261218/run/immich-reconnect.state` and `logs/reconnect.log` in the same release. These are private records. A saved state alone cannot prove that the monitor is alive.

## Large video uploads and stalled reads

The powered USB hub has a history of stalls. Treat the entire USB connection as unreliable. A steady light, a mounted volume and a successful API ping can all occur while a disk stops completing requests. The hub, cable, enclosure, disk, driver and power supply remain possible causes.

On 27 December a video of about 10 GiB reached the catalog. During metadata extraction, FFprobe read the video to build an index for HTTP Live Streaming (HLS). The WD Black stopped completing reads. One retry stalled again. Both access routes closed because both disks share the same media folder. The original and the failed job were retained.

### Reduce the read load

The [4.0.1 upgrade guide](UPGRADE.md) links the patch and shows how we tested it. On one synthetic 10.5 GiB MOV, the app read 55.4 MiB instead of 10.56 GiB during metadata and preview work.

- Keep background video conversion and real-time HLS off for direct playback. In stock 3.4.3 and 4.0.1, these settings alone still allow a full packet scan.
- Skip the packet scan only when both features are off. Keep the normal stream probe, capture date, duration and preview generation. Version 4 takes one frame and uses it for both image sizes.
- If you enable HLS later, extract metadata for the affected videos before using adaptive streaming. Run a small batch under supervision.
- Keep the upload and copy integrity checks in place. Skipping the HLS index does not verify a video. Keep an independent copy of the original.

### If a transfer appears to hang

1. Pause client retries. Look for a catalog entry and check the active or failed job. A client can finish uploading before the server finishes processing.
2. Check the USB monitor and the kernel counters. Compare completed reads and writes over time. Keep the phone, charger and disks connected.
3. Leave the automatic safety checks in control. Pending writes or uncertain counters require review. A timeout alone cannot establish that a reset is safe.
4. After recovery, verify both mounts, the job queue and sign-in on both routes. Keep a repeatedly failing job out of the automatic retry path. Do not run a library-wide retry.

This reduces avoidable reads. A long download, file copy or another device fault can still block the shared pool. The service can pause again to protect writes.

## When the drive stays visible

Every ten seconds the monitor reads kernel counters. It compares completed operations, transferred sectors, outstanding requests and SCSI completions. Progress or a gap of more than 20 seconds starts the timer again. It does not open a photo or video.

After three minutes without progress, the controller records a hold and asks Caddy to close both routes. A stalled write, a stalled Blue, activity on the other drive or missing permission requires review. The controller keeps the hold.

Only a confirmed **read stall on the WD Black** can qualify for one data interruption. This is a separate, optional permission. The following steps apply to this phone and hub.

1. Check power, USB host mode, the network, both disk identities, the mount IDs and the kernel's dirty pages. Check for media writers. Request a normal Immich stop. An unchanged idle connection with empty queues gets at least 30 seconds to close. The API must close before the USB action.
2. Confirm the blocked SCSI recovery thread for the Black and a blocked USB transfer. Check open handles, including the pool, the admin mounts and the raw devices. A live application worker blocks recovery.
3. Unmount the Blue normally. Write-protect the drive and its partition. Recheck the counters, the ports, the hub, both adapters and the models. The Blue must stay connected.
4. Save a one-attempt record on internal storage. The [port helper](services/native/immich343-stall.py) can clear the enable bit on the Black's downstream USB port. Power stays on. The controller never resets the hub or the phone. A shared hub can still drop both drives.
5. Allow up to 90 seconds for the Black to return. It must have a new kernel identity and a different partition device number. Protect it before detaching the old mounts. Continue with the stability and storage checks below.

If any required evidence is missing, review the hold. A drive that only starts responding again during isolation cannot authorize an interruption. Never repeat the action by hand to clear a hold.

## What happens after a disconnect

1. Every ten seconds the monitor compares the kernel device paths and inode numbers with those saved for the mounted drives. It also checks the partition nodes. It leaves media files alone. A second observation one second later confirms a change.
2. The controller records an incomplete recovery on internal storage and asks Caddy to return HTTP 503. It waits for API connections to close. It checks for writable media handles and confirms the app process identity before requesting a normal stop. PostgreSQL and Valkey stay on the phone.
3. The controller waits for stable power, USB host mode, Wi-Fi, the VPN route and two unchanged devices. A new disconnect or a long gap restarts the five-minute wait. It checks for pending disk operations and verifies the old mount identities before normal unmounts.
4. The controller identifies the disks again. USB letters can change. Model, geometry, NTFS serial and a private marker identify each member. Both disks must pass read-only NTFS checks. Each catalog original must occur on exactly one drive. The checker compares sizes when available. It does not read image or video contents.
5. Only after those checks pass can both disks become writable. The controller rebuilds the mergerfs pool, verifies its capacity, checks both markers and starts the API and worker privately. It checks the API response, anonymous access rejection and the pool again. It then restores HTTPS access and watches the new devices.

A busy mount, an active media writer or a failed check requires review. A missing drive can leave the controller waiting. Recovery time includes the stability wait and both disk checks. The monitor cannot correct a power fault. It never forces an unmount, repairs NTFS or starts a one-drive pool.

## When only home HTTPS stops

Three checks at 30-second intervals must show that port 443 is missing. The private API and the three other proxy listeners must still be present. The controller waits for idle disks and no established client connections. It compares Caddy's active configuration with the reviewed live profile over its private socket. It checks the firewall, network and mounts before requesting one reload of that profile. It leaves a maintenance configuration alone. The monitor checks for the listener again and records the result.

## Background reads

The second incident occurred during a scheduled file checksum scan. That timing does not identify the cause. We disabled scheduled file checksums in the private Immich configuration while investigating the USB connection. We kept the metadata jobs and the read-only startup checks.

The following fragment applies to Immich 3.4.3 and 4.0.1. Merge it into the existing configuration only if you accept the loss of scheduled content verification.

```json
{"integrityChecks":{"checksumFiles":{"enabled":false}}}
```

Path and size checks can miss damage to file contents. Keep a separate backup. Review the setting after the storage connection is reliable.

## Enable or pause recovery

This is an optional feature for an already provisioned two-drive installation. Adapt and review the device-specific settings in the controller and runtime first.

- Install `immich343-reconnect.sh` and `immich343-stall.py` beside `immich343-boot.sh` and `immich343-runtime.sh` in `/data/vsmart-native/bin`. Keep them root-owned. The admin environment needs Python 3 and access to the system mounts. Do not run either recovery helper by itself.
- In `/data/vsmart-native/immich343-20261218`, review both Caddy profiles under `root/edge/etc/caddy/`. The maintenance profile `hold05.Caddyfile` must close both routes with HTTP 503. The live profile `direct05.Caddyfile` must restore the approved routes and require sign-in for private data. They must use the same private Caddy administration socket.
- Put the two reviewed SHA-256 digests in `private/reconnect.sha256`. Use one line, maintenance digest first, one space, then the live digest. Keep the file root-owned with mode `0600`. The live digest must also agree with the startup configuration. Never publish this file.
- Leave `private/black-read-recovery` absent to disable the port action. To opt in, first map both drives to the verified hub and inspect the device-specific checks. Use a root-owned file with mode `0600` and one line of five space-separated values. Use the hub's sysfs name, hub vendor:product, shared bridge vendor:product, Blue port and Black port, in that order. Keep this file private. A cable or adapter change requires a new review. The helper assumes the tested ARM64 kernel and USB storage driver.
- The next successful boot starts the monitor automatically. The `watch` action attaches only to a known healthy, already running controller session. Confirm the current boot, launch record, app process and pool first. Do not use it to clear an incident.
- Before planned maintenance, set `.boot-paused` in the release directory. Confirm the monitor has stopped before normal shutdown. A hold does not eject a disk or stop a running API. To opt out of monitoring only, keep the digest file outside its active path. Removing a hold does not restart a stopped monitor.

The controller preserves `run/boot-incomplete/` on failure. Do not remove it to force a retry. Review the failure before restarting. Never unplug a disk to test this feature on a live library.

## What we verified

Both incidents required supervised recovery. We checked the running monitor on the restored phone. The [controller tests](services/tests/test_immich343_reconnect.py) simulate disconnects, stalls, busy mounts, power dips, a lost HTTPS listener and failed checks. The [port tests](services/tests/test_immich343_stall.py) use fake devices and intercept USB requests. We did not interrupt the live disks to test the new code.

The two drives provide combined capacity. Each original normally lives on one drive.
