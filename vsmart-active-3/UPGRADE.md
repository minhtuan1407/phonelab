# Immich 4.0.1 on the Vsmart Active 3

A large upload reached the catalog. Then FFprobe read the video again to prepare an index for HTTP Live Streaming (HLS). The WD Black stalled twice. Both drives share one pool, so the service closed access to protect writes. See [what to do during a stall](USB-RECOVERY.md#large-video-uploads-and-stalled-reads).

## What changed

[Pull request 1](https://github.com/minhtuan1407/immich/pull/1) changes video metadata extraction in the fork. It skips the packet index when background conversion and real-time streaming are both off. The stream probe, timestamps, duration, audio details, checksums and preview generation remain in place. Immich 4 makes both preview sizes from one frame.

The rule applies to all video sizes. Animated GIFs and configurations that need the index keep the original behavior. A client must support the original format for direct playback. If you enable HLS later, refresh metadata for affected videos in small batches.

| Workstation comparison | Bytes read from the same synthetic MOV |
| --- | ---: |
| Stock 4.0.1 | 11,342,589,677 |
| Patched 4.0.1 | 58,134,857 |

We traced reads of one sparse 10.5 GiB test file during metadata extraction and preview generation. The application read about 99.5% fewer bytes. Both runs generated two previews. These are application reads on a workstation. The test excludes the upload, the physical USB bus and the original video. A different container or a damaged file can still require long reads.

## Rebuild the application

Use the [reviewed merge](https://github.com/minhtuan1407/immich/commit/56fce91a55f35794547d1698c6138d4e44f8ec34) on the fork's `phonelab/4.0.1` branch. Its first parent is the [4.0.1 release](https://github.com/immich-app/immich/releases/tag/v4.0.1). Keep the server, web client, plugins and native modules from the same ARM64 build. A stock image at the same version still performs the scan.

Use Bash on a Linux workstation with Git, Docker Buildx and ARM64 execution support. The private output directory keeps the archive outside the checkout.

```bash
set -euo pipefail
umask 077
out=$(mktemp -d)
rev=56fce91a55f35794547d1698c6138d4e44f8ec34
tree=34868719ad2e9edacdebc8fde2135c1e97cc23d8
(
  umask 022
  git clone --depth 2 --branch phonelab/4.0.1 --single-branch \
    https://github.com/minhtuan1407/immich.git "$out/source"
)
cd "$out/source"
test "$(git rev-parse HEAD)" = "$rev"
test "$(git rev-parse 'HEAD^{tree}')" = "$tree"
test "$(git rev-parse HEAD^1)" = 276e3c4d6ad2090ae82fbd530a3cef6912ecae1a
test -z "$(git status --porcelain)"
docker buildx build --platform linux/arm64 \
  --build-arg BUILD_SOURCE_REF=phonelab/4.0.1 \
  --build-arg BUILD_IMAGE=v4.0.1 \
  --build-arg BUILD_SOURCE_COMMIT="$rev" \
  --file server/Dockerfile --output "type=tar,dest=$out/app.tar" .
cd "$out"
module=usr/src/app/server/dist/services/metadata.service.js
tar -xOf app.tar "$module" | sha256sum | cut -d' ' -f1 > app401.sha256
sha256sum app.tar app401.sha256 > SHA256SUMS
printf 'Private build directory %s\n' "$out"
```

Transfer the archive and pin over an authenticated connection. Check the manifest against the trusted workstation copy. Unpack into an empty staging root on internal storage. Preserve links and make the packaged files readable by the app user. Keep the local account files, resolver settings, secrets, device mounts and media mount separate.

The [launcher](services/native/immich343-runtime.sh) checks the package name and version and compares the compiled module with `R/private/app401.sha256`. Install the pin from the verified build as a root-owned file with mode `0600`. A missing pin, wrong version or changed module blocks startup. Never create a replacement pin from an unknown phone installation. The pin checks one module. The archive manifest covers the release.

## Upgrade an existing phone

The `immich343` names still identify the original boot scripts, service directory and mount paths. Keep those names and both disk identities. The [4.0.1 example](services/native/immich401.example.json) shows the local settings. Set the external address privately. Preserve the existing storage template and credentials.

1. Review the [v4 migration notes](https://immich.app/blog/v4-migration). Rehearse the change with a disposable database. Check power, internal space, memory, both mounts and the USB monitor.
2. Wait for active transfers and jobs to finish. Close access at the proxy. Pause automatic recovery and stop the API and workers cleanly. Stop on pending writes or an uncertain disk state.
3. Save the catalog on internal storage. Stop Valkey cleanly. Check the snapshot and each append log separately. Save the validated queue, application, configuration and startup files. Retain failed jobs without retrying them.
4. Keep PostgreSQL 14 with VectorChord 0.4.3 and Valkey 9.1.2. Clone the stopped application's database. Switch the database names in one transaction and block connections to the old copy. Let only the new application migrate the clone.
5. Use `start_app migration` in the supervised maintenance session. The worker rebuilds the location index on the first start. Its primary key can be missing temporarily. The API can answer during that time. Wait for both processes, the completed index and a clean schema check. Ordinary starts keep their shorter wait.
6. Check the migration count, owners, albums, memberships, shares, media paths, recorded sizes and checksums against the previous catalog. This checks database values without reading media. Check both mount markers, the queue, the API, the worker and sign-in protection.
7. If a check fails, keep access closed. Stop the new app. Restore the previous database name, queue, app and launcher together. Check them before reopening.
8. When all checks pass, rearm USB recovery and reopen HTTPS. Verify the local and remote routes. After clients resume, preserve any new uploads and database changes before considering a rollback.

The catalog and queue copies contain no original media. Keep a separate media backup. A software change cannot prevent every USB stall.
