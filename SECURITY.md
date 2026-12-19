# Private configuration

Treat this repository as a set of examples. A working installation also needs private files that you create and store outside the checkout.

| Component | Keep private |
| --- | --- |
| Vsmart | Disk identities, enrollment markers, storage manifests, unlock information, application passwords, database backups and signing keys |
| Network | Production names, Wi-Fi credentials, VPN profiles, private keys, peer lists, DNS logs and certificate bundles |
| Camera | Viewer accounts, device enrollments, access tokens, recordings and microphone data |
| Router | Modem identity, SIM information, SSH keys, dashboard credentials, backups, cellular settings and terminal logs |
| Optional integrations | Provider credentials, bot tokens, account grants, private prompts and message history |

## Before using the examples

- Replace the example hostnames and addresses consistently in DNS, access rules, certificate checks and service configurations.
- Set reachable upstream DNS servers in the phone and router settings. The example resolver addresses are reserved for documentation.
- For the router's optional [connection check](usb-4g-dongle/router/internal/control/connection_check.go), configure the route target, HTTPS trace endpoint and expected response host together.
- Create new credentials locally. Test values in source files are public.
- Keep the dashboard and privileged terminal on a trusted management network. Do not expose them over the cellular link.
- Review the storage checks against the actual hardware. A matching model name alone cannot identify a disk.
- Keep a verified independent copy of your data before any disk or boot change.

## Before publishing changes

Review the staged changes, filenames and complete history that you intend to share. Check photos for serial numbers, codes, reflections and location metadata. Ignore rules do not protect files Git already tracks.

If a credential becomes public, revoke or rotate it first. Remove the exposed value from shared files and history. Avoid posting private logs, full configurations or live access details in issues.
