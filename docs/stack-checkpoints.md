<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Stack checkpoints

`vm stack freeze` pauses every machine registered to a stack and writes a
checkpoint bundle. The command uses registered membership, including machines
omitted from a subsequently edited manifest. Every member must be running or
already frozen, without a pending boot operation.

```sh
vm stack freeze my-stack --output /srv/checkpoints/my-stack
vm stack down --force my-stack
vm stack restore /srv/checkpoints/my-stack
```

The output must be a new directory outside the vm state directory. Stack
teardown does not delete it. A failed capture retains its private staging
directory and leaves successfully paused machines frozen; it does not publish
an incomplete bundle. Never remove retained staging while a capture may still
be writing it.

The decrypted bundle contains `bundle.json` and chunks under `<stack>/<machine>/`:

- `execution.bin`: QEMU execution state, including RAM, CPU and supported device
  state. QEMU's emulator TPM migration state belongs in this stream when the
  machine has a supported software TPM.
- `disk.qcow2`: only the writable layer above the exact immutable base image.
  The base and its parent layers are dependencies, not copied into the bundle.
- `config-drive.img`: the original configuration drive, when present.
- `tpm/`: per-machine TPM storage and manufacturing metadata, when present.

The manifest indexes machine chunks by name and records their sizes, SHA-256
checksums, machine configuration, network identities, accelerator and QEMU
version. The bundle is owner-only because execution and disk state can contain
credentials. Files are flushed and hashed before publication. Fresh protected captures hash
disk and execution assets while streaming them into the encrypted archive,
then write the completed manifest as its last tar entry. This avoids a separate
full read of those assets. Packaging reads assets in 4 MiB chunks with one
buffer of read-ahead, bounding reader-buffer memory to 8 MiB while overlapping
reads with checksum calculation and compression. Packaging an existing bundle still verifies its
recorded checksums. Restore verifies
all chunks before registering resources and verifies each copy again.

New bundles use format version 6 and pin each disk base by its full image hash.
Capture requires a managed immutable base; it never silently flattens disks.
Restore requires the exact base image and its parent chain in the destination
image catalog. Import or pull them separately before restore. Restore verifies
their contents, reconnects each overlay to the destination paths, and preserves
the machine backing-image identity for future snapshots and image retention.
Version-1 flattened bundles and version-2/3 overlay bundles without embedded
device libraries remain readable. Older clients reject format-6 bundles.

Device packages follow the same reference model as base images. The saved stack
spec retains device links; device metadata pins the exact package digest. The
bundle contains device execution state and persistent files, but no device
package, shared library, or source tree. Restore requires the exact package in
the destination device cache; pull it by digest or build the identical package
separately before restoring. Mutable tags are never used to select replacement
code. Package integrity, host compatibility, and descriptor compatibility are
checked before any restored resources are registered. Libraries are loaded
from the destination package cache. Older snapshots containing embedded device
libraries must be recaptured; restore and conversion reject them rather than
loading or republishing embedded code.

Boot firmware packages retain their captured OCI reference and immutable digest.
Restore resolves that digest through the destination firmware package cache and
uses its local firmware path before registering machines or loading execution
state. A moved tag never selects replacement firmware, and the capture host's
cache path is not used to locate a package on the destination.

Snapshot preflight verifies each distinct immutable base layer once, including
ancestors shared by different images. Each machine still receives its own
compatibility checks. Verification is repeated for every new snapshot; results
are not cached across snapshots.

Restore requires the original stack to have been removed and its machine,
network and storage identities to be unused. The QEMU version must match.
Older vmctl releases could record the managed QEMU version for a VM without
native devices even though that VM ran the distro QEMU from PATH. Such a
checkpoint can fail the version check after this correction, even without a
QEMU upgrade. Its recorded version does not establish the actual capture
runtime, so restore does not automatically bypass the mismatch. If the original
VM is still running, capture a new checkpoint with the corrected vmctl release.

Capture records the running process executable version, even if the installed
runtime has changed since launch. Upgrading the managed native runtime from 10.2.4
to 11.1.0 enables NVMe execution-state capture, but does not convert existing
checkpoints: a checkpoint captured with 10.2.4 still requires 10.2.4 to restore.
Restore and resume needed older checkpoints before upgrading, then capture new
checkpoints after restarting those machines on the upgraded runtime. Retained
older runtime installations are not automatically selected during restore.
Use the same host and CPU configuration for this initial implementation; this
is not a cross-host migration contract. All machines load paused before any
are resumed. If restore fails, retained resources belong to the registered
stack and can be removed with `vm stack down --force <stack>` before retrying.
An interrupted checkpoint boot must not silently fall back to a fresh boot.

Network traffic and established transport sessions are not preserved. Guest
protocols must tolerate retransmissions, disconnections and timeouts.

## Password-protected snapshots

`vm stack snapshot` is an alias for `vm stack freeze`: it leaves the captured
machines paused. New captures are password-protected by default. Without a
password environment variable, capture prompts without echo and asks for
confirmation. Set `VM_STACK_SNAPSHOT_PASSWORD` to a nonempty value for automation.
Load it through your environment or secret manager; do not put a literal password
in shell history. No protection flag is needed:

```sh
vm stack snapshot my-stack --output /srv/checkpoints/my-stack
vm stack restore /srv/checkpoints/my-stack
```

A set but empty password variable is an error. Restore detects encryption
and uses the environment password when present, or prompts once. Prompts require
a terminal; piped stdin is not interpreted as a password.

Use `--insecure` to capture without encryption or a password prompt:

```sh
vm stack snapshot my-stack --output /srv/checkpoints/my-stack --insecure
```

`--insecure` overrides the password environment variable. The resulting bundle
contains plaintext assets, including the stack SSH private key when present.
Plaintext snapshots remain restorable without a password. Without `--insecure`,
noninteractive captures without a password fail before pausing any machine.
The plaintext `--bundle` overlay-conversion operation remains a conversion,
not a new capture.

Existing stacks retain their current SSH identity during database migration:
the existing global key is imported once into the keys table and associated
with every previously unbound stack. Migration does not contact guests, change
authorized keys, or require machines to be running. These stacks continue to
share their original key; newly created stacks receive independent keys.
Snapshots carrying an imported identity are encrypted by default too.

A protected directory contains a small public `bundle.json` describing only
the format, ciphertext size and checksum, plus `snapshot.tar.zst.age`.
All original assets and the original manifest, including stack YAML, machine
configuration, TPM and device state, and the stack SSH identity are inside the
encrypted archive.
Compression uses vmctl’s shared `compress` package, defaulting to zstd at the
fastest level with four workers and parallel blocks. See the request-scoped
[compression settings](project-config.md#compression). Encryption uses `filippo.io/age`: a fresh random file key, an
age scrypt password recipient (salted, work factor 18), and authenticated
ChaCha20-Poly1305 streaming encryption. A plain password hash is not used as
an encryption key. There is no password recovery without the password.

Capture first writes an owner-only plaintext staging bundle; protection then
compresses and encrypts it, atomically publishes the protected directory, and
removes successful capture staging. An uncertain capture failure retains staging
as described above; interrupted processes can also leave private staging.
Restore requires space for the decrypted bundle and restored machine storage.
It authenticates the complete archive and checks asset hashes before creating
resources, then removes decrypted staging. The restored stack YAML is retained
in owner-only local state so stack operations continue to work. Live restored
machine storage is plaintext, just as for an ordinary restore.

Protected registry transfers need no password: push uploads ciphertext directly
without another compression pass; pull returns the same protected directory. This first
format uses one archive/layer, so it does not support per-machine downloads or
reuse unchanged layers across newly encrypted snapshots. Unprotected bundles use per-file zstd layers for new uploads; existing gzip
layers remain readable.

### NICo measurement

The earlier flattened NICo bundle on Spark5 (ARM64), captured on 2026-11-15,
measured 237.02 GiB before protection. These historical measurements compare
compression settings against that same legacy bundle; new captures preserve
base-image dependencies instead of flattening disks.

| Protection implementation | Duration | Encrypted size |
| --- | --- | --- |
| Initial full verification pass, concurrency 4 | 1,070.729 s (17m 51s) | 98.405812 GiB |
| Single-pass verification, concurrency 4, parallel blocks off | 734.629 s (12m 15s) | 98.405812 GiB |
| Single-pass verification, concurrency 1 | 708.437 s (11m 48s) | 98.405812 GiB |
| Single-pass verification, concurrency 4, parallel blocks on (current default) | 337.234 s (5m 37s) | 98.438236 GiB |

Enabling `WithConcurrentBlocks(true)` splits the stream into compression jobs
processed in parallel. Merely increasing `WithEncoderConcurrency` did not enable
this mode in the earlier comparison. The current default took 52.4% less time
than the single-worker implementation and 68.5% less time than the original.
Encrypted output increased from 105,662,436,389 to 105,697,251,089 bytes:
33.20 MiB (0.033%). During polling, resident memory reached approximately 735 MiB
and CPU use approximately two cores; these are observed samples, not peak measurements.

Manifest structure is validated first; asset size and SHA-256 are verified while
streaming into the archive. Failed protection never publishes the staged bundle.
Encryption and password derivation are unchanged. A multi-job round-trip test
also verifies compatibility with the existing decryption and restore reader.

These streamed measurements excluded capture, archive disk writes, and upload;
no encrypted archive was retained. They used the Go zstd/age implementation above,
not the native `zstd` CLI. Runs were sequential against the same existing snapshot;
these are single-run observations, not a statistical benchmark.

The opt-in `TestMeasureProtectedSnapshot` test accepts an existing bundle through
`VM_TEST_SNAPSHOT_DIRECTORY`, optionally overrides encoder concurrency through
`VM_TEST_SNAPSHOT_WORKERS` and parallel jobs through
`VM_TEST_SNAPSHOT_CONCURRENT_BLOCKS`, and generates its test password in memory.

### Overlay-only NICo measurement

The same saved checkpoint was converted to version-2 overlays on Spark5.
All 14 guest-visible disks compared equal to the original standalone disks;
RAM, device assets, and stack YAML retained their original checksums.
The five distinct base images and their parent chains are external dependencies.

| Asset / operation | Legacy flattened bundle | Overlay bundle |
| --- | --- | --- |
| Disk files | 168.835815 GiB | 58.308228 GiB |
| All uncompressed assets | 237.024825 GiB | 126.497237 GiB |
| Compressed + encrypted stream | 98.438236 GiB | 57.466362 GiB |
| Compression + encryption duration | 337.234 s | 178.157 s |

Compression alone produced 61,688,975,628 bytes (57.452336 GiB) in 180.805 s.
Compression plus age produced 61,704,036,594 bytes in 178.157 s. These are
single-run observations using `fastest`, four workers, and parallel blocks;
the small timing difference between these two sequential runs does not measure
isolated encryption overhead. Both include source checksum verification and tar
framing, and exclude output-file writes and upload. No encrypted archive was retained.

The one-time conversion of the legacy bundle took 1,162.74 s, separately from
compression. This was not a fresh capture of the running stack. New captures
copy the existing top layer; the historical flattened checkpoint required
reconstructing a delta against its recorded base. Restoring the converted
bundle reconnects the live disks to those bases for subsequent captures.

## Registry storage

Publish an existing frozen bundle and download it into a new directory:

```sh
vm stack push --bundle /srv/checkpoints/my-stack registry.example.com/checkpoints/my-stack:snapshot
vm stack pull --output /srv/checkpoints/downloaded registry.example.com/checkpoints/my-stack:snapshot
vm stack restore /srv/checkpoints/downloaded
```

References must include an explicit registry and repository. There is no default
registry or organization namespace. Authentication uses the existing
`vm image login` credential store and standard container-registry credentials.
Keep checkpoint repositories private: memory, disks, TPM storage and device
policies can contain credentials.

Push prints an immutable repository digest. Pull also accepts that digest
instead of a tag. Repeating the same push is idempotent; changing an existing
tag requires `--replace`. Pull requires a new destination and never overwrites
an existing directory. Neither transfer command starts or stops machines;
the restore prerequisites above still apply.

The OCI artifact stores the bundle manifest as its config. Unprotected machine
and shared-device files are zstd-compressed in bundle-path order; protected
snapshots retain their existing encrypted payload. Both paths reuse the image
registry chunk planner to split encoded data into ordered blobs of at most
4 GiB. Pull joins these slices before decompression or decryption and verifies
the complete bundle files. Identical blob contents share registry storage.
Artifacts requiring multiple slices use the checkpoint-v2 transport format;
reading them requires an updated client. Existing checkpoint-v1 artifacts,
including unsliced protected snapshots and legacy gzip files, remain readable.
If a registry returns HTTP 400 for a full GET of an unsliced protected payload
larger than 256 MiB, `vm stack pull` requests the same blob in 256 MiB ranges.
It checks each response's byte range and verifies the complete ciphertext's
SHA-256 before making the checkpoint available for restore. Multipart
checkpoints and unprotected checkpoints use a full GET for each OCI blob.

Transfers stream payloads;
push temporarily stages compressed chunks on disk (under `TMPDIR`, or the
system temporary directory), and pull verifies sizes and checksums in a private
staging directory before publishing the completed bundle. Allow space for
compressed chunks when pushing and the complete uncompressed bundle when
pulling. This artifact is a frozen checkpoint, not a runnable container image.

Without `--bundle` or `--output`, `stack push` publishes YAML-declared VM image
build outputs. `vm stack pull -f stack.yaml` fetches remote VM images, device
packages, and firmware packages declared in that YAML. This is separate from
downloading a checkpoint. A YAML tag may have moved since capture: restore
still requires the exact base image hash recorded in the checkpoint.

## Supported configurations

Supported configurations use root-disk VMs, ordinary emulated devices or
native devices with explicit checkpoint support, and stack-owned, unpaired
managed networks. Additional volumes other than read-only BMC virtual media,
external firmware files, host network links, exported networks and external
device bindings are rejected. Active VFs require checkpoint-capable PF/VF
models and the frozen-VF factory extension.

Native devices register the [checkpoint SDK hooks](native-devices.md#device-checkpoints).
Every CPU is paused before device models are frozen. Only after all device
models have quiesced does capture copy disks and shared device files. Each
attachment's author-selected JSON model state travels in `execution.bin`,
alongside PCI configuration, MSI-X state and SDK BAR read memory. Shared device
files and the exact library used for capture live under
`<stack>/.devices/<device>/`. The manifest indexes these chunks by the device's
local stack name and retains its catalog and binding identities. Restore uses
the captured library, without rebuilding or resolving a moving package tag.
Device attachment workers start only after state has loaded. There is no
separate author-state version field or cross-library compatibility promise.

## Three-node Kubernetes acceptance

Run inside the disposable development VM described by the repository's
`deploy-vmctl-vm` skill. Import the Ubuntu image through `vm image export` and
`vm image import`, then use `integration/stack-freeze/cluster.yaml` and
`install-cluster.sh`. Set `VM_BIN` to the client under test and `VM_STATE` to its
isolated state directory. The test uses K3s v1.34.1+k3s1 with one control plane
and two agents. It records kernel boot IDs, a RAM-backed marker, a disk marker,
node identities and a ConfigMap before capture. Every node has a software TPM;
the test compares its endorsement key and certificate, NV data, PCR value, and
a resident transient object across restore. Acceptance requires these states,
identities and markers to survive teardown/restore, all three nodes to become
Ready, and new HTTP requests to the test workload to succeed.

Validation on 2026-11-14 used QEMU 10.2.1 with KVM inside the disposable
Ubuntu development VM. The three-node test passed after the original machine
storage was removed: boot IDs, RAM/disk markers, node and ConfigMap identities,
Ready nodes, workload pods and new Service HTTP requests all survived restore.
The TPM-enabled run on updated main also preserved each node's endorsement
key, certificate, NV data, PCR value and resident transient object. All workload
pods had zero restarts after restore. These checks cover the emulated software
TPM and ordinary QEMU devices, not native devices such as mlx5.

## mlx5 device acceptance

The `integration/stack-freeze-mlx5` fixture adds three independent checkpointable
mlx5 Ethernet PFs, one as each node's cluster NIC. The native frontend run on
2026-11-14 used QEMU 10.2.4 and KVM. After deleting the original machine and
device storage, restore preserved all Kubernetes, RAM, disk and TPM checks
above. All workload pods retained zero restarts. Guest ethtool allow/drop rules
remained installed on all three NICs, and new cross-node UDP traffic matched
the restored rules without reprogramming them. A second full cycle also passed,
including another check after a one-minute settling period. The fixture now
persists cluster addresses across network-service restarts; an unattended
package update exposed the earlier temporary-address configuration.

This validates the independent PF profile. GTA hardware steering forwarding
and deletion after model serialization are covered separately by the mlx5
model regression test; active VFs/SFs and remote firmware authorities are not
covered by this acceptance run. See the [fixture instructions](../integration/stack-freeze-mlx5/README.md).

## Convert a legacy flattened checkpoint

For an existing plaintext checkpoint that retained original machine image hashes:

```sh
vm stack snapshot --bundle /srv/checkpoints/legacy --output /srv/checkpoints/overlays
```

This is an offline conversion of the same checkpoint instant, not a new live
capture. The exact original images and their parent chains must already be in
the local catalog. Each standalone disk becomes an overlay containing only
the changes relative to its pinned base. Conversion verifies guest-visible
disk contents before publication. RAM, TPM, device state and stack YAML are
unchanged. The original bundle and running machines remain untouched.
Password options are not supported for this conversion command.

Stack bundle push/pull transfers these overlays and metadata; it does not
automatically publish or pull the referenced base images.

## Stack SSH identities

New stacks receive independent Ed25519 keypairs. The state database stores key
material in `keys`; each stack registration references its key through
`ssh_key_id`. Stack metadata and ordinary JSON responses contain only the ID.
Shell, file copy, and command-based readiness and health probes use this key.
Standalone machines use the key marked `default` in the same keys table.
Private-key files are derived caches; the database holds the key material.

Snapshot format 3 includes the stack key inside the encrypted payload by default;
`--insecure` stores it in the plaintext bundle metadata instead. Restore
validates the key ID and each machine's configured authorized key, installs the
key in the destination catalog, and binds the stack before loading or resuming
machines. No source-host private key needs to be copied. Formats 1 and 2 remain
readable. A protected snapshot's public metadata and registry layers expose no
plaintext key material. Publishing an unprotected key-bearing
bundle is rejected.

The destination's strict host-key checking policy still applies. Trusted guest
host keys remain in the destination's managed `ssh/identity.known_hosts` file;
a snapshot does not authorize its own server identity.

Existing stacks retain their imported identity and are not silently rotated during
an upgrade. New format-3 snapshots include that identity and can restore it on
another host. Older snapshots without an embedded key still require the original
identity to be available at the destination. A stack key persists through ordinary stack updates and partial
restores. Removing a stack removes its reference but retains key material in the
local catalog; automatic key garbage collection and rotation are not included.

## Repair metadata after a legacy restore

Older version-1 restores discarded the original base-image reference and did
not establish device lifecycle authorization or BMC power bindings. Recover missing metadata from the original plaintext checkpoint before capturing the running stack:

```sh
vm stack repair-checkpoint my-stack --bundle /srv/checkpoints/original
vm stack snapshot my-stack --output /srv/checkpoints/current
```

Repair verifies the checkpoint's machine identities and the exact immutable
images in the local catalog, then atomically repairs original image names, pinned
image references, and
missing device lifecycle authorization and BMC power bindings. Power bindings
come from the hash-verified captured stack YAML; conflicting existing bindings
abort the entire repair. Device identities and bindings must
match the checkpoint; existing valid authorization is preserved.
It does not pause guests, change disks, or require guest SSH. Conflicting
references or membership abort the repair.

A subsequent snapshot of a legacy standalone disk uses a temporary full capture
and safely computes its delta against the pinned image. It verifies equivalent
guest-visible contents and removes the temporary capture before publication.
The resulting bundle contains only disk overlays. Allow temporary disk space
for the largest standalone root disk and additional time for delta conversion.
New legacy restores retain their original image hashes. Every restore enables
device lifecycle authorization and the captured YAML’s BMC power bindings before
loading machine execution. Capture rejects
missing authorization before pausing guests. A device process that already
latched an authorization failure may require a restart after metadata repair.

## Measuring capture performance

Measure disk layout and concurrency separately. Keep the same host, stack,
immutable bases, compression settings, and workload for each comparison:

1. Capture the existing layout with `snapshot.capture-workers: 1` in `.vm.cfg`.
2. Restore that checkpoint through `vm stack restore` after removing the source
   stack. Current-format restore reconnects each overlay to its pinned base;
   subsequent captures avoid legacy standalone-disk conversion. Retain a verified
   checkpoint outside the state directory before removing a source stack.
3. Capture the restored stack with one worker, then with two workers. Check guest
   and application health after each resume, and retain each run's output and logs.

Record wall duration, archive bytes, per-machine disk/execution/hash durations,
and host disk I/O and CPU activity. Checkpoint stage events are in the daemon
journal. Legacy disk timings split into `legacy_full_disk`, `legacy_delta`, and
`legacy_compare`. `disk` includes all three; `capture_total` includes preflight,
freezing, devices, and every machine. `compress_encrypt` is a separate phase.
New captures also report disk/execution asset byte counts. Compare throughput
as well as duration if the workload changes asset sizes between runs.

Avoid concurrent builds or transfers during measurements. Record cache and
workload conditions; a single run establishes a useful direction, not a precise
speedup guarantee. Do not add nested durations together, and do not equate summed
parallel worker durations with wall time. Failure runs are not timing samples.

The repository includes a single-run harness (Linux, Python 3.11+):

```sh
python3 scripts/benchmark-stack-capture.py my-stack --output /outside/state/run-1 \
  --health-check /path/to/cluster-health-check
```

Set `VM_STACK_SNAPSHOT_PASSWORD` in the invoking environment, or explicitly pass
`--insecure`. Use `log-level: info` to retain stage timings. The output directory
must be new; the harness stores the checkpoint, binary hash, stage events, wall
duration, host resource samples, and health results there. It resumes the original
processes only after a successful capture. Failed captures remain frozen for
inspection. The health hook must be an executable and may implement its own
readiness wait; omitting it checks process identity only, not application health.

### BMC virtual media

Snapshots include immutable, read-only BMC virtual media when the BMC and its
power target belong to the captured stack. Media bytes, content hashes, catalog
identities, ownership, attachment slots, and inserted/ejected state survive
restore. Restored paths point into the destination catalog. Encrypted snapshots
protect media bytes and metadata along with the rest of the checkpoint.

Media insertion and ejection update next-boot intent. Restart the target with
`vm restart` to apply pending attachment changes before taking a snapshot.
Launch records retain the ordered attachments, including their media slots.
VMs started by an older version must be restarted before checkpointing attached
media, because their runtime records lack this evidence.
Capture rejects media that differs from the running hardware, changes during
capture, or belongs to a BMC or target outside the stack. Restore rejects
conflicting media identities or storage before registering guests.
Once machine locks are held, capture rechecks the complete media inventory,
including ejected uploads. If media was added, removed, or changed after
preparation, capture rejects the snapshot; retry to capture the current inventory.

New snapshots containing media use bundle format 6. Existing formats 1–3 and 5
remain readable; restoring format-6 snapshots requires a vmctl version that
supports format 6. This does not change the stack YAML schema.
