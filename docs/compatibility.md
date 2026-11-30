<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Version 1 compatibility and support

Version 1 stabilizes the documented Vmctl interfaces used to assemble
local and cross-host labs. A lab is the operator-facing environment, not a new
stable resource or API; hosts still own independent state and stacks. See the
[lab model](lab-model.md). Example labs—including the complete NICo lab—are
consumers of the Vmctl interfaces, not stable Vmctl product surfaces. Host-safe
example contracts run in the Vmctl validation gate; VM example acceptance is
supplemental.

Prepare the host using [host setup](user/installation.md) and run `vm doctor`
to check readiness before starting a lab.

## Semantic versioning

The project follows Semantic Versioning for documented Vmctl behavior. Within
the 1.x line, releases may add commands, flags, YAML fields, JSON fields, state
migrations, and new explicitly versioned formats. They do not remove or change
the meaning of the stable surfaces below without a major release.

Undocumented Go packages, exact human-readable prose, internal SQLite tables,
temporary paths, QEMU command-line details, and example-specific contracts are
not stable APIs. Stable structured fields remain additive: callers must ignore
unknown JSON fields.

## Stable surfaces

| Surface | Version 1 promise |
| --- | --- |
| CLI | Documented commands, options, exit-code classes, and machine-readable output retain their meaning throughout 1.x. New optional fields and commands may be added. Exact prose and help layout may improve. |
| Stack YAML | Quoted root markers `version: "0.1"`, `version: "0.2"`, `version: "0.3"`, `version: "0.4"`, `version: "0.5"`, `version: "0.6"`, and `version: "0.7"` are accepted throughout 1.x. An omitted marker is interpreted as legacy 0.1 throughout 1.x. Unsupported, malformed, numeric, blank, or null markers fail before state opens. Format 0.3 adds optional stack-owned `networks.<name>.link.interface` intent without changing older grammars. The optional `vms.<name>.cpu_model` final override is accepted in every supported format. Formats 0.6 and 0.7 interpret explicit `nics: []` as zero ordinary managed NICs; omitted/null lists and earlier formats retain the default NIC. Existing files require no migration; older clients reject unsupported versions before runtime mutation. Format 0.7 adds canonical registry VM references, missing-image acquisition, and build-only source existence checks; formats 0.1–0.6 retain their image contracts. |
| Project config | Documented `.vm.cfg` fields and precedence retain their meaning throughout 1.x. Unknown fields continue to fail closed. |
| Image artifacts | Single-disk `.vmi` schema `vm.image/v1` with identity version 2 remains importable throughout 1.x. `vm.image/v2` bundles may contain an ordered QCOW layer chain; identity versions 3 and 4 remain importable. New artifacts use identity version 5 with the zero-block-aware disk digest described in [image transfer](image-transfer.md#image-identity); their identities still cover the effective CPU model. Existing image hashes are preserved. State schema 40 and version-5 artifacts require an updated executable. Migrated local identity-version-1 records remain locally readable but are not transferable. |
| Registry images | Legacy `vm.image/v1` and `vm.image/registry/v2` objects remain pullable throughout 1.x. New pushes use `vm.image/registry/v3`, which may map one logical VM layer to multiple ordered OCI blobs while retaining the same VM identity and local chain. Older clients cannot pull v3 objects. |
| Network pairing | Version-2 offer/response tokens and their `vmp2o`/`vmp2r` prefixes remain accepted throughout 1.x. One pair joins one managed network on each of exactly two hosts and carries guest Ethernet traffic without stack pairing metadata. A future protocol uses a new prefix rather than reinterpreting an old token. |
| State | A newer 1.x binary migrates state created by an older supported 1.x binary. Migrations preserve accepted state and are forward-only; downgrade after migration is unsupported. SQLite tables are not a user API. |

Deprecations are announced in the changelog and release notes before a stable
surface is removed. The stable formats listed above are not removed during
1.x. Security fixes may reject inputs that were previously accepted when
continued acceptance would be unsafe or corrupt state.

## Host support

Release archives are published for Linux amd64 and arm64. Automatic dependency
and host setup support Debian and Ubuntu on both architectures; runtime
qualification remains separate from installation support.

A heterogeneous lab can pair networks between hosts in different support
tiers, but pairing does not upgrade either host's tier. Each host must satisfy
its own runtime and dependency boundary. Native placement is recommended:
x86_64 guests on amd64 hosts and aarch64 guests on arm64 hosts use KVM when it
is available, while cross-ISA guests use slower QEMU software emulation.

A supported host may be physical or virtual. Qualification depends on the
observed interfaces, not the chassis: a clean VM is valid when it owns its
kernel and systemd user manager and exposes the real AppArmor, KVM,
vhost-vsock, namespace, and networking boundaries under test. A container that
shares its host kernel can validate packaging and host-safe behavior, but it
cannot by itself qualify kernel- or service-manager integration.

| Host | Support level | Notes |
| --- | --- | --- |
| Debian or Ubuntu, amd64, systemd user manager | Supported Vmctl host | `vm host setup --apply` and `vm setup` own the installation path. Distribution QEMU and networking packages are used. |
| Other Linux amd64 hosts | Manual / best effort | The runtime can work when equivalent QEMU, managed passt, vhost-vsock, iproute2, ACL, WireGuard, and service dependencies are installed, but automatic host setup is unavailable. |
| Linux arm64 hosts | Binary provided; best effort | Debian and Ubuntu support automatic dependency and host setup. Other distributions require manual setup. The runtime model supports aarch64; the clean-host runtime matrix is not yet qualified. |
| Non-Linux hosts | Unsupported | Runtime networking, devices, namespaces, and service ownership are Linux-specific. |

KVM is optional; native guests fall back to QEMU TCG when it is unavailable.
`/dev/vhost-vsock` is required for the supported runtime. Packer is a required
host dependency because image construction is a Vmctl operation, although
running or transferring an existing image does not invoke it. `vm doctor`
reports the effective host capabilities, including the `systemctl` and
user-manager support required to register the daemon, before mutation.

Long-lived QEMU and network-anchor processes are launched directly and are
identified by PID, procfs start time, and host boot ID rather than by
per-resource systemd units. Enabling lingering keeps the user manager and its
processes available across ordinary logout, but does not turn runtimes into
boot-persistent services. User-manager teardown and host reboot stop active
runtimes; daemon startup reconciles saved state without automatically restarting
a VM.

L1 host compatibility on the checked-in Debian, Ubuntu, and Rocky images
supplies clean setup, doctor, user-daemon, and read-only command evidence. A
clean L1 VM can qualify Vmctl host behavior when it satisfies the capability
boundary above. Complex functional acceptance runs separately on L0 hardware;
neither matrix expands the Vmctl host support table or blocks a Vmctl release.

## Upgrade and rollback

Before opening durable state with a newer binary, stop machines and make an
operator-managed copy of the entire state directory when host or artifact
recovery is required. When an existing SQLite schema needs upgrading, `vm`
holds the state lock and automatically creates a verified, owner-only rollback
point beside `state.db` before migration starts. That file supports schema
rollback in the same state directory; it does not include images, machine
disks, keys, or other owned artifacts.

If a schema upgrade must be rolled back, stop the daemon, preserve the upgraded
directory, restore the rollback point matching that exact source/target schema
pair as `state.db`, and discard the upgraded database's WAL/SHM files before
running the compatible older binary. Do not restore while the daemon is
running, edit migration tables, or run two binary versions against one state
directory. See [state-migrations.md](state-migrations.md) for naming,
durability, retention, and restore constraints.

Run `vm version --format json` to compare binary provenance and supported
formats before an upgrade. Release notes identify migrations, deprecations,
known limitations, and the exact qualified revision.
