# How we installed SSH, Pi-hole and Immich on a Vsmart Active 3

**The workstation builds the software. The phone runs it.** We used a rooted Android 10 phone with a 64-bit ARM processor. Its kernel lacks features that Docker needs. We unpacked Linux filesystems on the phone and used Magisk's BusyBox to start the programs with [`chroot`](https://man7.org/linux/man-pages/man2/chroot.2.html). Each program sees its own directory as `/`. All programs share Android's kernel, network and ports.

```text
Workstation   Build or export ARM64 filesystems
                         |
              Verify and transfer once
                         v
Vsmart        Android + Magisk
              |
              +-- Alpine + Dropbear         SSH administration
              +-- Pi-hole                   DNS and local photo address
              |
              +-- Caddy --> Immich web, API and background workers
                               |-- PostgreSQL + VectorChord   catalog
                               |-- Valkey                     jobs
                               +-- mergerfs                   media
                                      |-- WD Blue  /Immich
                                      +-- WD Black /Immich
```

This is a record of a **migration with an existing library**. The boot scripts expect an initialized database, a saved queue and two known disks. They cannot install a new server on a blank phone. For a new Linux server, see [Immich's Docker Compose installation](https://docs.immich.app/install/docker-compose/).

[Android](#1-prepare-android-and-the-private-working-directory) · [SSH](#2-install-ssh-in-the-alpine-administration-filesystem) · [Pi-hole](#3-install-pi-hole-and-configure-home-dns) · [Build](#4-build-the-immich-release-on-the-workstation) · [Services](#5-connect-the-local-services) · [Storage](#6-attach-the-media-without-changing-catalog-paths) · [HTTPS](#7-use-one-https-address-at-home-and-away) · [Startup](#8-enable-startup-after-the-private-restore) · [Checks](#9-check-the-result)

## 1. Prepare Android and the private working directory

We started with a V530A (`coconut`), Magisk root, authenticated Android Debug Bridge (ADB) access and a working USB host connection. The kernel provides `/dev/fuse` for the disk mounts. Magisk provides `/data/adb/magisk/busybox`. We used Android's initial mount namespace so the startup scripts see the same mounts.

Before adapting the scripts, read the [private configuration checklist](../SECURITY.md) and [power notes](../LEARNING.md#power-consumption). Keep a separate copy of the original media and a restorable database dump. Keep the previous installation stopped during the restore.

In this guide, `V` means `/data/vsmart-native`. `R` means `V/immich343-20261218`. Both are on internal phone storage.

```text
V/
|-- bin/                    launchers, Python wrapper and checks
|-- specs/                  trusted shell definitions for SSH and Pi-hole
|-- config/                 private settings and service holds
|-- rootfs/admin/           Alpine Linux
|-- rootfs/pihole/          Pi-hole Linux filesystem
|-- data/pihole/            persistent Pi-hole configuration
+-- immich343-20261218/     R
    |-- root/               db/, queue/, app/ and edge/ filesystems
    |-- bin/                mergerfs and local helpers
    |-- data/               Blue/, Black/, Pool/ mount points and backup-state/
    |-- private/            drive identities, configuration hashes and boot approval
    |-- run/                progress and restart records
    +-- logs/               private diagnostics
```

Keep `R` owned by root with mode `0700`. Put `svc.sh`, `boot-power.sh`, `immich343-boot.sh`, `immich343-runtime.sh` and `immich343-check.py` from [services/native](services/native/) in `V/bin`. Keep service definitions writable only by root. [svc.sh](services/native/svc.sh) executes them as shell code. A chroot alone provides no security boundary.

## 2. Install SSH in the Alpine administration filesystem

1. Unpack an Alpine Linux ARM64 root filesystem into `V/rootfs/admin`. We used Alpine 3.20 for this build. Choose a [supported release](https://alpinelinux.org/releases/) for a new installation and check package compatibility.
2. Inside Alpine, run `apk add --no-cache dropbear python3 py3-dnspython ca-certificates`. The service definition only launches Dropbear.
3. Run [admin-setup.sh](services/native/admin-setup.sh) with `--pool` inside the prepared Alpine environment. It installs NTFS tools and verifies the ARM64 mergerfs 2.42.0 binary. Stage that binary separately at `R/bin/mergerfs` for the release.
4. Put the operator's **public** key in Alpine's `/root/.ssh/authorized_keys`. Keep the private key on the client. Use permissions `0700` for `.ssh` and `0600` for the file.
5. Provision the three host keys listed in [admin-sshd.conf](services/native/specs/admin-sshd.conf) under `/etc/dropbear`. We retained the same server identity during migration. Generate unique host keys for another device.

The supervisor mounts `/proc`, `/sys`, `/dev`, `/dev/pts` and shared memory. The separate `/dev/pts` mount lets SSH allocate a terminal. [Dropbear](https://manpages.debian.org/bookworm/dropbear-bin/dropbear.8.en.html) runs on TCP 22 with password login disabled. Verify its host fingerprint through a trusted channel.

An SSH login opens Alpine. The bind mount `/native` gives that shell access to `V`. For example, the Immich startup record is `/native/immich343-20261218/run/immich-boot.state` there.

## 3. Install Pi-hole and configure home DNS

We exported the ARM64 filesystem of `pihole/pihole:2026.10.1` with [crane export](https://github.com/google/go-containerregistry/blob/main/cmd/crane/doc/crane_export.md). The [crane installer](services/native/install-crane.sh) checks the tool archive. The [image list](services/native/fetch-images.sh) records the image digest.

**Do not run the whole image fetcher on this installation.** It replaces service directories and selects Immich 3.4.2. To export only Pi-hole, run this from the repository root on a workstation with crane.

```sh
set -eu
umask 077
stage=$(mktemp -d)
image=$(awk '$1=="fetch" && $2=="pihole" {print $3}' vsmart-active-3/services/native/fetch-images.sh)
case "$image" in docker.io/pihole/pihole:*@sha256:*) ;; *) exit 1 ;; esac
crane export --platform linux/arm64 "$image" "$stage/pihole.tar"
sha256sum "$stage/pihole.tar"
```

1. Unpack the verified Pi-hole archive into an empty `V/rootfs/pihole`.
2. Install [pihole.conf](services/native/specs/pihole.conf) and the SSH definition in `V/specs`. The Pi-hole definition maps `V/data/pihole` to `/etc/pihole`. It mounts `V/config/secrets/pihole_webpasswd` read-only.
3. Replace the example resolvers in both `svc.sh` and `pihole.conf` in your private copy. Set the local photo record and the matching check in `immich343-runtime.sh` together.
4. Restrict TCP and UDP 53 to trusted clients. Limit the web console on TCP 8080 to administrators. This [Pi-hole configuration](https://docs.pi-hole.net/docker/configuration/) listens on all interfaces.
5. Configure home clients to use Pi-hole. Confirm that a lookup returns the phone's local address. A client using another resolver can take the public route.

Open the administration page on the trusted network and check the [dashboard totals and query chart](../README.md#pi-hole-dashboard). Keep the client list and query log private.

The optional [blocklist hook](services/native/vsmart-blocklist.sh) calls the [Python wrapper](services/native/python3) and [updater](services/update_blocklist.py) from `V/bin` every half hour.

## 4. Build the Immich release on the workstation

We built Immich **3.4.3** from a synchronized fork. Its source tree matched the [upstream release commit](https://github.com/immich-app/immich/tree/3cda48cf1587ab1d7bece6a52418bc78b4f98789). The Android integration lives in this project. Document any application changes in a separate pull request on the fork.

Use a Linux workstation with Git, Docker Buildx for `linux/arm64` and crane. Set `IMMICH_FORK` to your fork's clone URL without embedded credentials. This build excerpt uses the [server Dockerfile](https://github.com/immich-app/immich/blob/3cda48cf1587ab1d7bece6a52418bc78b4f98789/server/Dockerfile) and a [filesystem tar export](https://docs.docker.com/build/exporters/local-tar/).

```bash
set -eu
umask 077
out=$(mktemp -d)
rev=3cda48cf1587ab1d7bece6a52418bc78b4f98789
tree=1b73aed2c79ea0dd4c29469a37f9f323c41b8cba
git clone --no-checkout "$IMMICH_FORK" "$out/source"
cd "$out/source"
git checkout --detach "$rev"
test "$(git rev-parse 'HEAD^{tree}')" = "$tree"

docker buildx build --platform linux/arm64 \
  --build-arg BUILD_SOURCE_REF=v3.4.3 \
  --build-arg BUILD_IMAGE=v3.4.3 \
  --build-arg BUILD_SOURCE_COMMIT="$rev" \
  --file server/Dockerfile --output "type=tar,dest=$out/app.tar" .

# Read both pinned image references from the same checkout.
db=$(awk '$1=="image:" && $2~/^ghcr.io\/immich-app\/postgres:/ {print $2}' docker/docker-compose.yml)
queue=$(awk '$1=="image:" && $2~/^docker.io\/valkey\/valkey:/ {print $2}' docker/docker-compose.yml)
case "$db" in *@sha256:*) ;; *) exit 1 ;; esac
case "$queue" in *@sha256:*) ;; *) exit 1 ;; esac
crane export --platform linux/arm64 "$db" "$out/db.tar"
crane export --platform linux/arm64 "$queue" "$out/queue.tar"
cd "$out"
sha256sum app.tar db.tar queue.tar > SHA256SUMS
printf 'Build directory %s\n' "$out"
```

The [matching Compose file](https://github.com/immich-app/immich/blob/3cda48cf1587ab1d7bece6a52418bc78b4f98789/docker/docker-compose.yml) supplies the PostgreSQL and Valkey images. Transfer the archives over an authenticated connection. Check `sha256sum -c SHA256SUMS` against the trusted manifest before extraction. Unpack into separate **empty staging directories**. Preserve Linux owners, modes and symbolic links. Keep archives and restored data outside Git.

## 5. Connect the local services

The [runtime script](services/native/immich343-runtime.sh) supplies the environment, mounts, working directories and start commands that a container engine normally handles. Each root needs `/usr/bin/setpriv`, read-only access to `/proc`, selected device files and a temporary `/dev/shm`. The launcher gives each service a separate user ID and drops capabilities. Check that IDs 57040 through 57043 are free. Give each service access to its own working files.

| Directory | Component | What we installed or restored |
| --- | --- | --- |
| `R/root/db` | PostgreSQL 14 and VectorChord 0.4.3 | `db.tar`, database files and a shared memory compatibility library. The database listens on loopback port 15434. |
| `R/root/queue` | Valkey 9 | `queue.tar`, a private `/work/photos.conf` and local job data. Immich uses its Redis connection settings on loopback port 16384. |
| `R/root/app` | Immich web, API and background workers | `app.tar`, [immich.json](services/immich-config.json) and private database and queue credentials. The API listens on loopback port 12283. |
| `R/root/edge` | Caddy | A separate ARM64 Linux filesystem with `/bin/caddy`, `setpriv`, a private proxy configuration and certificate storage. |

**PostgreSQL.** This kernel lacks System V shared memory. We compiled [sysvshm-shim.c](services/native/sysvshm-shim.c) with [build-shim.sh](services/native/build-shim.sh) in an ARM64 Debian Bookworm environment with the source at `/src`. The resulting `/usr/local/lib/libsysvshm.so` inside the database root provides the small shared segment that PostgreSQL needs. Only the database commands load it through `LD_PRELOAD`. Never run two database servers against that data directory.

**First restore.** We prepared the database role, restored the existing [Immich database backup](https://docs.immich.app/administration/backup-and-restore/) privately and retained the original media paths. The runtime expects database `livephoto`, role `immich_app` and a version 14 cluster at `/var/lib/postgresql/data` inside the database root. The app reads its password from `/config/db.secret`. It disables first-user setup.

**Valkey.** Initialize the authenticated queue privately before enabling automatic startup. Bind it to loopback and enable `appendonly yes`. Match the queue's `/work/auth` with the app's `/config/valkey.secret`. Keep `/data/appendonlydir` inside the queue root. On restart, `valkey-check-rdb` checks the base snapshot and `valkey-check-aof` checks incremental logs. A failed check stops startup.

**Immich.** Set the external address in the private `/config/immich.json`. The launcher runs `tini` and `server/bin/start.sh` from `/usr/src/app`. This starts the API and workers. The build includes the web client, Sharp and FFmpeg. Preview quality is 85. Thumbnail and metadata jobs each use one worker slot. Machine learning and automatic video conversion stay disabled.

## 6. Attach the media without changing catalog paths

```text
R/data/Blue/Immich  ----+
                        +--> R/data/Pool --> /usr/src/app/upload inside Immich
R/data/Black/Immich ----+
```

Each NTFS disk has `Immich/{library,upload,thumbs,encoded-video,profile,backups}`. The combined view must contain a valid `.immich` marker for each directory. The launcher also maps `R/data/backup-state` to `backups/yucca` in that view.

We recorded each disk's model, partition size, NTFS identity and member marker. The [storage checker](services/native/immich343-check.py) uses the private enrollment files described in the [provisioning checklist](services/README.md#local-provisioning-checklist). Enroll your own verified disks. Never create markers to bypass a failed check.

On startup, the controller checks both disks under write protection. It runs `ntfsfix --no-action` and `ntfsresize --info` before it uses NTFS-3G to mount them read-only. It checks each catalog path and compares sizes when the catalog has that information. Each original must occur exactly once. Only then can the controller mount both disks for writing and create the pool.

Mergerfs selects the eligible drive with the most free space for new files. The minimum free space setting is `8G`. Two 500 GB drives give about 931.5 GiB. Each file has one copy in the pool. A database dump alone cannot restore the photos.

## 7. Use one HTTPS address at home and away

```text
Home DNS     -> phone address          Public DNS -> cloud address
                         |                                     |
Home client -> phone Caddy on 443      Remote client -> cloud Caddy on 443
                         |                                     |
                         |                    WireGuard -> phone Caddy on 2283
                         |                                     |
                         +----> Immich on loopback 12283 <-----+
```

Configure WireGuard on Android and the cloud proxy with private peer settings. Restrict the tunnel listener to the proxy. The separate port 2284 is for certificate challenges. Forward the full site and live connections as described in [Immich's proxy guide](https://docs.immich.app/administration/reverse-proxy/).

Install the reviewed Caddy configuration at `R/root/edge/etc/caddy/direct05.Caddyfile`. Store its lowercase SHA-256 digest in `R/private/direct05.sha256`, owned by root with mode `0600`. Adapt the LAN address, DNS record, tunnel route and firewall rules together. Keep SSH, ADB, the Pi-hole console, PostgreSQL and Valkey off the public internet.

## 8. Enable startup after the private restore

These [Magisk hooks](https://topjohnwu.github.io/Magisk/guides.html) run as root. We installed them with mode `0700` under `/data/adb`.

| Installed path under `/data/adb` | Source and purpose |
| --- | --- |
| `post-fs-data.d/01-vsmart-boot-cpu-cap.sh` | [Early CPU cap](services/android-boot-cpu-cap.sh) limits both clusters to 793 MHz. |
| `service.d/20-vsmart-server.sh` | [Android startup](services/android-startup.sh) installs network rules and starts the [power guard](services/native/boot-power.sh). |
| `service.d/30-vsmart-native.sh` | [Native launcher](services/native/vsmart-native.sh) starts Pi-hole and SSH, then calls the [Immich controller](services/native/immich343-boot.sh). |
| `service.d/31-vsmart-blocklist.sh` | [Blocklist updater](services/native/vsmart-blocklist.sh) waits for the power guard. |

Review hook 20 carefully. It changes the system-wide low-port policy and requests authenticated network ADB. Its network setup also loads the [VPN rules](services/android-algo-access.sh) from `/data/adb/vsmart-server/algo-access.sh`.

The power guard waits for five stable minutes before raising the cap to 1.326 GHz. The controller requires unlocked Android storage, the expected Wi-Fi and tunnel routes, USB host mode and both disks. It requires more than 2,200 MiB of available memory at preflight and 1,900 MiB before the app starts. It checks the database, queue, catalog and pool before starting Immich. Caddy starts last.

Only arm `R/private/autostart` after private validation. This root-owned file has mode `0600` and holds the installation boot ID. It takes effect on a later boot. The markers `.owner`, `.live-343` and `.pool-20261218` identify the prepared release. Keep the older launchers paused. The controller's `allowed()` function lists the required holds in `V/config`.

Avoid `svc.sh start immich`, which selects the older service. Preserve `run/boot-incomplete` after a failure and investigate the recorded stage before retrying.

To monitor the disks after startup, follow [USB recovery](USB-RECOVERY.md#enable-or-pause-recovery). The optional helper requires two reviewed Caddy profiles and a private digest file. The live digest must match `R/private/direct05.sha256`. Configure the maintenance profile to close both client routes before you enable the monitor.

The monitor checks for stalled requests as well as disconnects. The USB port action is off by default. Only this hardware combination has a reviewed procedure for a [read stall on the Black](USB-RECOVERY.md#when-the-drive-stays-visible). Keep the hub and port details in the private installation. Read the [checksum setting and its trade-off](USB-RECOVERY.md#background-reads) before changing the scan schedule.

## 9. Check the result

From a privileged **Android shell**, use the status commands below. The Alpine SSH shell has a different filesystem view.

```sh
V=/data/vsmart-native
sh "$V/bin/svc.sh" status admin-sshd
sh "$V/bin/svc.sh" status pihole
sh "$V/bin/immich343-boot.sh" status
```

Check the current boot ID against the record. Look for both base services running and `online complete`. Check DNS and the HTTPS certificate from home and away. The status endpoint `/api/server/ping` should return `pong`. An anonymous request to `/api/users/me` should return HTTP 401.

These checks establish service availability. They cannot prove the integrity of every photo or guarantee recovery after sudden power loss. See [offline tests](../docs/offline-tests.md) and [field notes](../LEARNING.md#know-when-the-server-is-ready).
