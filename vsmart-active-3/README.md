# Vsmart Active 3 photo server

This project uses a rooted Vsmart Active 3 (V530A, Android device name `coconut`). Android manages the phone and USB connection. Linux services run in separate filesystem roots on the phone.

The reference installation uses Android 10, Magisk, a powered USB-C hub and two 500 GB laptop drives. Check the kernel interfaces and power supply on your device before you adapt any scripts.

We use [Immich 4.0.1 with a direct playback patch](UPGRADE.md). It avoids an extra scan of large videos when both conversion modes are off. Read the [USB recovery guide](USB-RECOVERY.md) if the app stops responding.

Start with [how we installed the services](INSTALL.md) for the build commands, private setup and boot sequence. See [storage pricing](PRICING.md) for the four purchases.

Read the [connection order and recovery notes](../LEARNING.md) before connecting the drives. The [power measurements](../LEARNING.md#power-consumption) separate phone input from the two drives' power requirements.

## Where the data goes

| Location | Contents |
| --- | --- |
| Internal phone storage | Application files, PostgreSQL 14 catalog, Valkey job queue and private service settings |
| WD Blue and WD Black | Two independent NTFS filesystems. Each contributes its `Immich/` directory to one mergerfs pool. |
| Immich process | The combined directory appears at `/usr/src/app/upload`. |

```text
Blue/Immich/  -----+
                   +-- Pool/  -->  /usr/src/app/upload/
Black/Immich/ -----+               |-- upload/          incoming originals
                                   |-- library/         originals organized by storage template
                                   |-- thumbs/          previews and thumbnails
                                   |-- encoded-video/   playback copies, if enabled
                                   |-- profile/         profile pictures
                                   +-- backups/         database dumps, if configured
```

The mergerfs create policy selects the eligible disk with the most free space. A file stays on one disk. Earlier files can remain on the other disk. The pool does not rebalance files automatically.

The [Immich storage panel](../README.md#one-terabyte-in-immich) shows the two drives as one 931.5 GiB library.

A database backup preserves information such as album membership. It cannot replace a missing photo or video. Keep copies of the originals and database on separate storage.

## What happens after power returns

1. Android must start first. A software guard cannot fix a phone that fails before Android starts.
2. [The power guard](services/native/boot-power.sh) starts with a 793 MHz limit. It requires five minutes of stable readings before increasing the limit to 1.326 GHz.
3. [The service launcher](services/native/vsmart-native.sh) handles the base services. The Immich controller waits for its power, network and USB conditions.
4. [The startup controller](services/native/immich343-boot.sh) checks both disks under write protection. It checks the database, queue and catalog before enabling writes.
5. [The runtime](services/native/immich343-runtime.sh) mounts the pool, starts Immich and confirms the pool before publishing HTTPS.

The startup time varies. A missing disk, an unexpected volume, a failed check or an interrupted previous startup can keep Immich offline. Inspect the cause before clearing a hold. The controller does not repair a damaged disk.

If a drive stalls or reconnects, see [USB recovery](USB-RECOVERY.md). Check the separate monitor status before you act on an old startup record. A successful API ping alone cannot confirm that both disks work.

## One hostname, two routes

The example name is `photo.lab.example.org`. On the home network, Pi-hole points it to the phone at `192.168.50.55`. The public route uses a reverse proxy and a private WireGuard tunnel. Both routes need a certificate for the same hostname. Clients that use a public resolver can take the public route even at home.

The phone runs the Immich API, workers, catalog and queue. The [4.0.1 settings](services/native/immich401.example.json) use 85% preview quality and disable machine learning and video transcoding. A client must support the original video format if no playback copy exists.

## Files to read first

| Area | Entry point |
| --- | --- |
| Service layout and private inputs | [Service notes](services/README.md) |
| NTFS identity, original paths and queue files | [Boot checks](services/native/immich343-check.py) |
| Local DNS | [Pi-hole service definition](services/native/specs/pihole.conf) |
| Device-specific screen and disk policies | [Screen policy](services/screen-off/ScreenPolicy.java) · [Disk policy](services/usb-reconnect/DiskPolicy.java) |

The public tree includes launch scripts and tests. It omits the Android boot image, installed Linux roots, compiled Immich build, database, private network configuration and drive enrollment files. The [offline checks](../docs/offline-tests.md) do not need them.
