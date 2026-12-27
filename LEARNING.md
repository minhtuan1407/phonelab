# What we learned running Immich on a Vsmart Active 3

This phone has one USB-C port. It must receive power and act as the USB host for two hard drives at the same time. We saw the phone charge while both drives were invisible to Android.

## Connect the hub, then power, then the drives

This is the owner's preferred order for the Vsmart and the Baseus 6-in-1 hub. Start with the drives disconnected and the phone able to run on its battery. If the server is already running, leave the cables in place.

```text
1   Empty hub  -- HOST cable -->  Vsmart USB-C
2   Charger    -- power ------->  Hub PD input
3   First HDD  -- data -------->  Hub USB port
    Second HDD -- data -------->  Another hub USB port
```

1. Connect the empty hub's fixed **HOST** cable to the phone.
2. Connect the wall charger to the hub's **PD** (Power Delivery) input. Confirm that Android shows charging or full.
3. Connect the two hard drives to the hub's **data** ports, one at a time. Let the first drive spin up before connecting the second.
4. Confirm that Android still reports power and sees **both disks**. Let the startup controller check the volumes.

We have no evidence that the WD Blue or WD Black must go first. If the phone resets or a disk disappears, stop. Decline any format or repair prompt. We saw both drive lights on while Android reported zero disks.

**Why we connect power before the disks.** A different phone and hub combination lost both USB devices when we connected the charger. With the disks disconnected, the hub can switch power sources without interrupting a disk write.

**What worked during recovery.** After the battery connector was reseated, the phone started while connected to a computer. We then moved the running phone to an already powered hub with both disks attached. We still cannot count on an unattended cold start after a power outage.

## Power consumption

**We measured power at the phone.** The complete two-drive server has no recorded wall measurement.

```text
Wall outlet --> Charger --> Powered hub
                                |-- Vsmart USB input  <-- measured here
                                |-- USB enclosure and WD Blue
                                +-- USB enclosure and WD Black
```

### What the phone drew

These readings come from earlier recovery work, before the current two-drive setup.

| Activity | Samples | Average USB input | Highest sample |
| --- | ---: | ---: | ---: |
| Read files from one USB drive | 49 | 0.61 W | 1.21 W |
| Import media to internal storage | 1,067 | 0.92 W | 3.80 W |
| Verify files and decode previews | 164 | 1.04 W | 3.38 W |

The MT6370 charger chip reported voltage and current together about every ten seconds. We multiplied volts by amps for each sample, then averaged the results. The samples include pauses and have gaps. They can miss short spikes. The battery can also supply power.

During a separate screen wake, one sample reached **5.66 W** (4.525 V at 1.25 A). A USB stall followed. That timing alone cannot establish the cause.

### What the drives can draw

Western Digital lists these figures for the bare drives. The USB enclosures, hub, phone and charger losses are extra.

| Drive | Average idle | Average read/write | Peak current at 5 V |
| --- | ---: | ---: | ---: |
| [WD Blue WD5000LPVX](https://documents.westerndigital.com/content/dam/doc-library/en_ie/assets/public/western-digital/product/internal-drives/wd-blue-hdd/specification-sheet-wd-blue-mobile-sata-hdd.pdf#page=3) | 0.55 W | 1.4 W | 1.00 A |
| [WD Black WD5000LPLX](https://documents.westerndigital.com/content/dam/doc-library/en_us/assets/public/western-digital/product/internal-drives/wd-black-hdd/product-brief-western-digital-wd-black-mobile-hdd.pdf#page=2) | 0.85 W | 2.0 W | 1.07 A |
| **Both drives** | **1.40 W** | **3.4 W** | **2.07 A** |

If both drives reached their rated peaks together, they would draw **10.35 W at 5 V**. We did not measure a simultaneous peak. Check the hub's per-port and combined current limits separately from the charger's wattage.

### Estimate monthly electricity use

Use a plug-in energy meter at the wall to include the entire setup. Install it only during a planned shutdown with both drives safely unmounted. Record at least 24 hours of normal use, starting and ending at a similar battery level.

For a 30-day month, [multiply average watts by 720 hours and divide by 1,000](https://www1.eere.energy.gov/education/pdfs/lesson301.pdf#page=14). For example, a **5 W** average at the wall would use **3.6 kWh per month**. This is an example until we have a wall reading.

## CPU performance under the power limit

How much CPU performance did we keep after limiting the clock speed? Earlier power failures made us cautious. We left Immich and Pi-hole running, waited for the disks and photo clients to go idle, then loaded two cores at a time.

The [Helio P60](https://www.mediatek.com/products/smartphones/mediatek-helio-p60) supports up to 2 GHz. Our [startup script](vsmart-active-3/services/native/boot-power.sh) starts both CPU clusters at a 793 MHz limit. After five stable minutes, it raises the limit in steps to **1.326 GHz** to reduce sudden changes in power demand. Actual clock speeds can be lower.

We used `stress-ng 0.17.08` with two low-priority workers for two seconds per pair. They multiplied single-precision numbers (FP32). One GFLOPS means one billion floating-point operations per second.

| CPU cores | FP32 multiplication |
|---|---:|
| Core 0 + 1 | 4.64 GFLOPS |
| Core 2 + 3 | 4.65 GFLOPS |
| Core 4 + 5 | 3.32 GFLOPS |
| Core 6 + 7 | 3.24 GFLOPS |
| **Estimated combined** | **15.85 GFLOPS** |

**We measured the four pairs separately.** The estimate adds their unrounded rates. We never loaded all eight cores together. They share power and cooling, so we cannot infer a sustained eight-core speed from this sum.

The difference between pairs made more sense when we checked the clocks. In separate single-core runs, core 2 reached 2.32 GFLOPS at a reported 1.326 GHz. Core 6 reached 1.60 GFLOPS at 910 MHz. Both worked out to about 1.75 multiplications per reported clock cycle.

The highest battery temperature we sampled was **28.3 °C**. Neither drive reported an I/O error, and we observed no service interruption. This test measures CPU arithmetic. [Immich transfer speeds](#read-transfer-speeds) also depend on storage and the network.

The [vsmart-fp32 guide](vsmart-active-3/FP32.md) explains the calculation, the stop conditions and how to display these results without running the workload.

## Recognize a power problem before Android starts

The phone stopped vibrating when we connected power. A computer detected its early bootloader about every five seconds. Android never finished starting. With the battery disconnected, we saw the early bootloader again.

After the owner reseated the battery cable connector and reassembled the phone, Android started. The battery gauge still read 100% while voltage fell from 4.147 V to 3.838 V during the hub transfer. The connector, battery and power circuit all remain possible causes.

**If this happens again**, ask a repair technician to inspect the connector, test the battery under load and check the power circuit. Leave the phone assembled. USB power alone did not sustain startup in our observation.

Use a hard, nonflammable surface with airflow. The cardboard in the [bench photo](docs/images/vsmart-bench.jpg) was temporary. Stop using and charging the phone if the battery swells, leaks, smells unusual or gets unusually hot. See [Fire and Rescue NSW charging guidance](https://www.fire.nsw.gov.au/fire-safety/home-fire-safety/topics/shop-charge-and-recycle-safely) and [U.S. Fire Administration battery guidance](https://www.usfa.fema.gov/prevention/home-fires/prevent-fires/batteries/).

## How we installed the services

The workstation built the ARM64 release. The phone runs Dropbear for SSH, Pi-hole for DNS and Immich for photos. Each service has a Linux filesystem and shares the Android kernel. The workstation can disconnect after installation.

We kept PostgreSQL and Valkey on the phone. Immich waits for both USB drives. SSH and Pi-hole can start independently, so we can inspect a failed startup before Immich opens the library.

See the [installation guide](vsmart-active-3/INSTALL.md) for the build commands, the first restore and the Magisk hooks. The [storage costs](vsmart-active-3/PRICING.md) cover both disks and both enclosures.

## Know when the server is ready

| Stage | What happens |
| --- | --- |
| Android starts | The [power guard](vsmart-active-3/services/native/boot-power.sh) initially limits both CPU clusters to 793 MHz. After five stable minutes, it raises the limit in steps to 1.326 GHz. |
| Power, network and disks are ready | The [startup controller](vsmart-active-3/services/native/immich343-boot.sh) waits for stable conditions. A loss of power readiness extends the wait. |
| Both disks are read-only | The controller checks disk identities, NTFS metadata and storage markers. It starts PostgreSQL and Valkey on internal storage and checks the catalog paths. |
| Storage checks pass | The controller enables writes, checks the combined pool, starts Immich and opens HTTPS last. |

In the successful hub transfer, the controller recorded `online complete` **6 minutes 52 seconds** after its wait began. Android was already running. A failed disk check can keep Immich offline indefinitely. Pi-hole or SSH can work before the photo library is ready.

## A ping can succeed while the disks are offline

One day, both drives came back under new device names while Android kept running. The app could answer a ping, but it still tried to use the old mounts. A boot script alone could never see this happen.

We restored the pair under supervision. Then we added a [USB monitor](vsmart-active-3/USB-RECOVERY.md) that watches the identity of each device. It can rebuild the pool after both drives return and pass their checks. A busy mount or failed check stops recovery for review. We tested disconnects with simulated disks to protect the only copy of some originals.

### A drive can stall without disconnecting

The next time, the WD Black was still in the device list. Four reads had stopped. The API still answered a ping. We had to look at completed disk requests to see the problem.

We closed access and protected the Blue. We interrupted only the Black's data link. The drive came back in about three seconds. Checking both filesystems and matching the catalog took longer. Every original matched its path and size.

The monitor now checks progress too. It can interrupt the Black's data link once, only with explicit permission and evidence of a read stall. If a write is pending, it stops for review. We simulated this sequence offline. We did not cause another outage.

A scheduled checksum scan had been running. We paused that scan while we investigate the USB connection. The timing alone cannot tell us what caused the stall. Checking file sizes cannot detect every change to a photo or video.

The CPU limit controls frequency. It cannot guarantee a power draw or help a phone that resets before Android starts.

## A completed upload can still cause a long read

We uploaded a large video. It reached the catalog, then the whole site went offline. FFprobe was reading the video again to build an index for streaming. A second attempt stalled the WD Black again. We already had video conversion off.

This hub has stalled before. We treat the USB connection as unreliable and avoid unnecessary reads in software. The [incident and recovery notes](vsmart-active-3/USB-RECOVERY.md#large-video-uploads-and-stalled-reads) explain why the two drives still need a shared safety check.

## Protect the library when a drive stalls

- **Check background jobs even when uploads are idle.** A video conversion kept a playback copy open during one stall. We disabled automatic video transcoding to reduce background work. Clients may need to play the original video format.
- **Stop new requests before moving cables.** Stop the API and workers normally. Wait for open files and pending writes to clear. Unmount the pool and both disks before disconnecting them.
- **If shutdown or unmount hangs, stop there.** Leave the drives powered. A forced disconnect previously left filesystem records inconsistent. Investigate the blocked operation before attempting recovery.
- **Keep an independent backup.** The two 500 GB drives provide about 931.5 GiB in [one media folder](vsmart-active-3/README.md#where-the-data-goes). Each file lives on one disk. A catalog backup alone cannot recover a missing original.

## Read transfer speeds

The [download screenshot](docs/images/immich-download.png) shows **3.5 MB/s**, or **28 Mbit/s**. At that rate, the remaining 792 MB would take about **3 minutes 46 seconds**. That is consistent with the browser's four-minute estimate.

An earlier single-drive setup served a 128 MiB video segment over local HTTPS in 6.879 seconds, about **19.5 MB/s**. A short segment and a complete file can give different results. The hub, CPU settings and storage layout have also changed.

For a useful comparison, record the route, file size and elapsed time for a completed transfer. Divide the bytes received by the elapsed seconds. A client on home Wi-Fi can still use the cloud proxy if it uses public DNS. The hostname alone cannot identify the route.

[Back to the architecture diagram](README.md#how-it-works)
