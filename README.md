# phonelab

A rooted Vsmart Active 3 runs Immich, Pi-hole and SSH on Android. Two 500 GB USB hard drives give Immich **1 TB of storage**. The phone keeps the database and job queue on internal storage.

[Installation](vsmart-active-3/INSTALL.md) · [Immich 4.0.1 and USB stalls](vsmart-active-3/UPGRADE.md) · [Hardware and storage](vsmart-active-3/) · [Pi-hole dashboard](#pi-hole-dashboard) · [Pricing](vsmart-active-3/PRICING.md) · [Lessons learned](LEARNING.md)

## How it works

```text
At home   -- HTTPS ---------------------------+
                                              |
Away      -- HTTPS --> OCI -- WireGuard ----->+
                                              |
                                              v
                  +----- Vsmart Active 3 -----+----------------+
                  |  Pi-hole answers home DNS queries          |
                  |  Caddy --> Immich +-> PostgreSQL (catalog) |
                  |              |    +-> Valkey (job queue)   |
                  |              v                             |
                  |        One media folder (mergerfs)         |
                  +--------------+-----------------------------+
                                 |
                          Powered USB hub
                          /             \
                 WD Blue, 500 GB    WD Black, 500 GB
```

**One address, two routes.** At home, Pi-hole gives the client the phone's local address. Photos travel directly between the client and the phone. Away from home, a proxy on Oracle Cloud Infrastructure (OCI) forwards requests through a WireGuard tunnel.

**Two drives, one library.** Mergerfs combines the two media directories. Each file lives on one drive. Keep a separate backup because one hub failure can disconnect both drives.

**Startup checks.** The [startup controller](vsmart-active-3/services/native/immich343-boot.sh) mounts both drives read-only first. The [storage checker](vsmart-active-3/services/native/immich343-check.py) compares the catalog with both disks before the controller enables writes.

**If storage stops responding.** A drive can still appear in Android while its reads have stopped. The [USB monitor](vsmart-active-3/USB-RECOVERY.md) detects stalled requests and changed devices. It pauses access and checks both disks before reopening. Pending writes during a stall require manual review.

## Build and operate the server

Clone phonelab on your Linux workstation.

```sh
git clone https://github.com/minhtuan1407/phonelab.git
cd phonelab
```

[How we installed SSH, Pi-hole and Immich](vsmart-active-3/INSTALL.md) follows the ARM64 build from the workstation to the phone. It covers PostgreSQL, Valkey, the two drives, HTTPS and automatic startup.

[Read the field notes](LEARNING.md) for the hub connection order, battery connector symptoms and drive checks before Immich starts.

## The photo server in use

![A Vsmart Active 3 connected to a powered Baseus hub with two 500 GB WD drives in USB enclosures](docs/images/vsmart-immich.png)

### One terabyte in Immich

The two drive labels add up to 1 TB in decimal units. Immich reports the combined capacity in binary units. At the time of this screenshot, it showed **165.2 GiB used out of 931.5 GiB**.

| Bench setup | Immich on an iPhone |
| :---: | :---: |
| <img src="docs/images/vsmart-bench.jpg" width="170" alt="The phone, two drives and powered hub together on the bench"> | <img src="docs/images/immich-storage.png" width="540" alt="Immich account panel showing 165.2 GiB of 931.5 GiB used"> |

The account panel is an AI-edited excerpt. It keeps the account details and storage reading and omits the server address and photo grid.

### Storage cost

We paid **356,582 VND (about US$13.86)** for the two 500 GB hard drives and two USB enclosures after discounts and credits. This excludes the phone, hub and charger. See [item prices in VND and USD, the exchange rate and order images](vsmart-active-3/PRICING.md).

### Power consumption

The phone's USB input averaged **0.92 W during import** and **1.04 W during verification** in an earlier recovery. The hub and drives draw additional power. We have no wall reading for the complete server. See the [measurements, drive ratings and monthly energy calculation](LEARNING.md#power-consumption).

### CPU performance

With the CPU limit in place, two cores reached **4.65 GFLOPS** in a short single-precision multiplication test. We tested one pair at a time to limit the load on the running server. See [all four measurements](LEARNING.md#cpu-performance-under-the-power-limit) or [reproduce the table offline](vsmart-active-3/FP32.md).

### Transfer speeds

![Immich on an iPhone uploading a 918.0 MiB file at 11 MB/s with 11% complete](docs/images/immich-upload.png)

![Browser showing a download in progress at 3.5 MB/s with 126 MB of 918 MB received](docs/images/immich-download.png)

| Direction | Displayed speed | Progress at capture |
| --- | ---: | --- |
| iPhone to Immich | 11 MB/s | 11% of 918 MiB |
| Immich to browser | 3.5 MB/s (28 Mbit/s) | 126 MB of 918 MB |

Each screenshot shows one moment in a transfer. Neither establishes a sustained rate or a speed limit. See [how to compare transfer speeds](LEARNING.md#read-transfer-speeds).

AI edits hide the drive labels, filenames, private thumbnail and server address. The table uses the readings from the original screenshots.

## Pi-hole dashboard

Pi-hole runs on the same phone. It answers DNS requests from home devices and gives Immich clients a direct route to the server.

![Pi-hole dashboard with 24,951 queries, 14,386 blocked, 57.7 percent blocked and 705,919 domains on lists](docs/images/pihole-summary.png)

Pi-hole blocked **14,386 of 24,951 DNS queries** from 11 active clients. The 57.7% figure counts queries. One device can ask for the same domain many times.

![Pi-hole chart of total queries over a day, with repeated peaks in blocked requests](docs/images/pihole-queries.png)

Both images come from the live dashboard. They show totals and time intervals only. See [how we installed Pi-hole and configured home DNS](vsmart-active-3/INSTALL.md#3-install-pi-hole-and-configure-home-dns).

## What you can use

The repository contains source code, example settings and offline tests. The configuration files use example hostnames, DNS resolvers, network addresses, hardware identifiers and accounts. Supply your own private settings before deployment.

1. Check the [phone requirements](vsmart-active-3/INSTALL.md#1-prepare-android-and-the-private-working-directory).
2. Run the [offline checks](docs/offline-tests.md) on a Linux workstation.
3. Review the [private configuration requirements](SECURITY.md) before adapting any service.

The scripts depend on a specific Android kernel and two known drives. Running them unchanged on other hardware can interrupt service or cause data loss.
