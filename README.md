# A homelab built from a phone and a 4G dongle

A Vsmart Active 3 runs Immich on two USB hard drives. A separate 4G dongle runs Alpine Linux as a pocket router. Each project works independently.

## How it works

```text
PHOTO SERVER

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

POCKET ROUTER

Wi-Fi client   --> UFI003 hotspot --> 4G modem --> Internet
USB or Wi-Fi   --> Local firewall --> HTTPS dashboard
```

**One address, two routes.** At home, Pi-hole gives the client the phone's local address. Photos travel directly between the client and the phone. Away from home, a proxy on Oracle Cloud Infrastructure (OCI) forwards requests through a WireGuard tunnel.

**Two drives, one library.** The phone keeps the catalog and job queue on internal storage. The pool combines both drives into about **931.5 GiB**. Each file lives on one drive. Keep a separate backup because one hub failure can disconnect both drives.

**Independent router.** The dongle shares its cellular connection over Wi-Fi. You can open its dashboard over USB or Wi-Fi even when cellular data is down.

## Explore the projects

| Project | What it does | Where to start |
| --- | --- | --- |
| [Vsmart Active 3](vsmart-active-3/) | Serves Immich, answers local DNS requests and checks both drives before startup. | [Startup controller](vsmart-active-3/services/native/immich343-boot.sh) · [Storage checks](vsmart-active-3/services/native/immich343-check.py) |
| [USB 4G dongle](usb-4g-dongle/) | Shares a cellular connection and provides a local HTTPS dashboard on a UFI003 board. | [Router service](usb-4g-dongle/router/cmd/routerd/) · [Dashboard](usb-4g-dongle/router/web/) |

## The photo server in use

![A Vsmart Active 3 connected to a powered Baseus hub with two 500 GB WD drives in USB enclosures](docs/images/vsmart-immich.png)

| Temporary bench setup | Immich on an iPhone |
| :---: | :---: |
| <img src="docs/images/vsmart-bench.jpg" height="396" alt="The phone, two drives and powered hub together on the bench"> | <img src="docs/images/immich-upload.png" height="396" alt="Immich showing a 918 MiB upload at 11 percent and 11 MB per second"> |

The app showed **11 MB/s** at one point during a **918 MiB** upload. Speed varies during a transfer. AI edits cover the drive labels in the first photo and the filename and thumbnail in the screenshot.

## What you can use

The repository contains source code, example settings and offline tests. Lab hostnames, DNS resolvers, network addresses, hardware identifiers and accounts are examples. Supply your own private settings before deployment.

1. Read the guide for your board.
2. Run the [offline checks](docs/offline-tests.md) on a Linux workstation.
3. Review the [private configuration requirements](SECURITY.md) before adapting any service.

The phone scripts depend on a specific Android kernel. The router scripts depend on a specific partition layout. Running them unchanged on other hardware can interrupt service or erase data.
