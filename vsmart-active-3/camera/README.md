# Optional camera

The [Android capture service](android/src/net/homelab/vsmartcamera/) supplies camera video and audio. The [Go web service](web/) provides sign-in, live view, the light control, two-way audio and recording playback. The [web client](web/static/) contains English and Vietnamese text.

The photo server can operate with the camera paused. This directory contains the camera source for a separate setup. It includes no recordings, signed application, TLS keys or enrolled devices.

## Access

Use named sign-in by default. Keep the Android bridge private. Provision credentials and signing material outside the repository.

The web service starts its shared-address watcher only when `CAMERA_TRUST_SHARED_IP=1`. It also requires a compatible split HTTPS configuration, viewer configuration and an enrolled gateway. A shared public address can include guests. Leave this option unset for private use.

Review [the access logic](web/trusted_network.go) and [the device rules](android-device-rules.sh) before changing access. The hostname and addresses in this tree are examples.

## Testing

The [offline checks](../../docs/offline-tests.md) use generated frames, test accounts and synthetic audio. The Android build, installation and provisioning scripts are separate. They can download dependencies, create private files or modify a device.
