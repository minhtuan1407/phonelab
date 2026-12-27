# Vsmart services

The [installation guide](../INSTALL.md) explains how we prepared the Linux filesystems, restored the catalog and connected the services.

Start with the [native launcher](native/vsmart-native.sh) and the [Immich startup sequence](native/immich343-boot.sh). The [4.0.1 build](../UPGRADE.md) keeps the original boot paths. The scripts assume an existing, provisioned device. They use Android-specific paths and root permissions.

## Which deployment to read

| Files | Purpose |
| --- | --- |
| [boot-power.sh](native/boot-power.sh) and [android-boot-cpu-cap.sh](android-boot-cpu-cap.sh) | Control load while Android starts and wait for stable input power. |
| [immich343-runtime.sh](native/immich343-runtime.sh) | Run the database, queue, app and Caddy in separate roots. Check the network, protect the disks and expose the combined media path. |
| [immich343-check.py](native/immich343-check.py) | Check NTFS volume identity, catalog paths and the Valkey append-only file manifest. |
| [immich401.example.json](native/immich401.example.json) | Current direct playback settings. Set your own external address before installation. |
| [native/specs](native/specs/) and [svc.sh](native/svc.sh) | Definitions for base services and older application versions. |
| [compose.yaml](compose.yaml), [storage_pool.py](storage_pool.py) and [hdd-pool.sh](native/hdd-pool.sh) | Earlier container, guest and storage arrangements. These use different paths and enrollment rules. |

Do not start two service stacks against the same database or disks. The older image fetcher targets a different Immich release. It cannot provision the 4.0.1 runtime.

## Local provisioning checklist

The native base is `/data/vsmart-native`. The release directory in this example is `immich343-20261218`. Confirm the following in a private working copy.

- Provide a compatible Android kernel, Magisk BusyBox, FUSE support and the admin root. Check the bind mounts and service user IDs.
- Supply matching application files, a compatible database and queue, private credentials and the local HTTPS configuration.
- Adapt the example DNS entry, WireGuard addresses, routing checks and firewall rules together. Keep the database and queue on loopback.
- Review the Caddy configuration independently. The runtime expects its lowercase SHA-256 digest in `private/direct05.sha256`, owned by root with mode `0600`.
- Enroll each drive separately. The runtime reads `private/Blue.ntfs`, `private/Black.ntfs` and the corresponding `*.pool.sha256` files. It also checks drive geometry, model, member markers and application directories.
- Review the autostart conditions and hold files in the controller. Keep older service launchers paused.

Keep the enrollment files outside Git. Never copy example identifiers to a disk to make a check pass. A missing original, duplicate path or unexpected file size requires investigation.

## Reading a startup failure

The release keeps a startup state in `run/immich-boot.state` and a stage log in `logs/boot.log`. Record the failing stage before changing anything. If a USB operation stalls, avoid repeated mount attempts. Preserve any incomplete uploads and verify your independent backup before repair.
