<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Changelog

All notable core product changes are recorded here. This project follows
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Examples demonstrate ways to build on `vm`; they are
not part of the core compatibility promise.

## [1.0.0] - Unreleased

### Added

- `vm wait <machine> --observed <state>` returns a settled matching observation
  immediately or waits for a matching reconcile. Use `--operation <id>` to
  wait for a specific power request to reach a terminal state.

- `vm ps [machine]` shows desired state, last known state, and reconciliation age alongside status. CLI and BMC reads leave active reconciliation alone. Independent machines can reconcile during the same sweep. `vm kill` and BMC force requests wake the target’s graceful shutdown wait. A pending force-stop survives daemon restart. Machine inspect joins active work for its target up to the reconciliation timeout. Use `vm inspect --no-wait` to read the committed snapshot immediately. `vm ps` shows consecutive reconcile failures while a machine is retrying.
- `vm-bmc-virsh reset` acknowledges accepted requests on a terminal. Use `--verbose` for acknowledgement in redirected output.

- Device packages can declare I²C targets on BlueField-3 BMC buses 0–15 and
  handle synchronous transfers, including repeated START reads. Stack planning
  and direct launches reject unsupported boards, invalid placement, and address
  conflicts with other targets or onboard peripherals.

- `vm-bmc-virsh tpm-clear-on-reset power-target` stages a clear for the BMC's
  bound virtual TPM. The next cold start re-enables clearing with platform
  authorization, clears owner data, and preserves endorsement identity.
  Failures block startup with retry diagnostics. Stack snapshots preserve
  pending requests; restoring saved execution defers clearing until cold boot.
- `vm stack identity <stack> [--path | --public]` prints a known stack's guest
  SSH identity: the private key path, materialized from the state database
  when missing, and the OpenSSH public key. Key material is never printed.
- `vm-bmc-virsh` can escalate its own accepted `GracefulRestart` to
  `ForceRestart` when `VM_BMC_GRACEFUL_RESTART_FORCE_AFTER` is set. It is off
  by default, and the vm daemon still never escalates a graceful operation by
  itself. `library/bmc/run-bmc-mock.sh` passes the setting into the bmc-mock
  container.
- A shared PCI hardware planner with explicit-address reservations, collision
  diagnostics naming both owners, persisted endpoint and bridge positions,
  stable remove/re-add behavior, and reserved package SR-IOV ranges. Device
  and volume membership changes restart the existing stack VM. Arbitrary NIC,
  native-device and inserted-media count quotas are removed, along with
  `max_nic_slots` and `--max-nic-slots`. Existing machines acquire their first
  saved map on the next launch, which can change legacy addresses.

- Stack `memory_merge`, a per-VM boolean that controls whether QEMU marks the
  guest's RAM as mergeable by host KSM. `memory_merge: false` starts the VM
  with `mem-merge=off`; omitting it keeps QEMU's default. It replaces appending
  `mem-merge=off` to `machine_type`, and the two cannot be combined.
- Stack `netboot.protocols`, the set of network boot protocols a VM's EDK2
  firmware enables. `[http]` disables EDK2 PXE so a guest network-boots over
  UEFI HTTP only, as a BlueField DPU does; omitting `netboot`, or `[pxe, http]`,
  keeps the firmware default.
- Local-first lab infrastructure for composing VM, image, network, stack,
  runtime-daemon, readiness, and health workflows on direct QEMU hosts.
- Managed passt egress and TCP or UDP port forwarding from a selected host
  address through the per-user daemon. The default listener uses loopback TCP.
- Rootless flat L2 networks, explicit host exports, port publication, dynamic
  NIC attachment, and guest-transparent two-host WireGuard/VXLAN pairing for
  architecture-native lab placement.
- Versioned `.vmi` image artifacts with four-way OCI registry transfer,
  automatic 4-GiB payload chunking for large logical layers, and pull
  compatibility for retained registry-v1 and registry-v2 objects.
- Strict stack formats 0.1 through 0.7, including VM-owned image builds,
  optional inferred tags, typed build arguments, explicit build-before-up
  behavior, stack-owned links to existing Ethernet interfaces, and persistent
  raw block volumes with explicit guest attachment, firmware images, and
  explicit zero-NIC guests in format 0.6.
- Format 0.7 stack image publishing with `vm stack push` and `vm stack pull`,
  full registry references as local image names, missing-image acquisition
  during `up`, and deployment without VM build sources. Older formats retain
  their image-resolution and validation behavior.
- Recipe-owned QCOW parents, direct image build arguments, and reusable Ubuntu,
  BMC, DHCP, DPU, NAT, and PXE image recipes.
- MIT licensing with NVIDIA copyright notices and enforced SPDX headers
  across first-party source and documentation.
- Executable-owned Debian/Ubuntu host dependency installation with a scoped
  HashiCorp APT repository for required Packer.
- Host-safe unit, recovery, example-contract, race, vet, and build gates plus
  direct-host L0 functional, main-push L1 host-compatibility, and manual
  reusable-library acceptance suites.
- Direct QEMU and network-anchor processes with strong persisted identities,
  daemon-start reconciliation, validated stale-worker pruning, and exact owned
  process teardown.
- Crash-recoverable QEMU launch preparation that durably records pending
  runtime ownership before process creation and prunes incomplete launches
  after an interrupted worker.
- Layer-inherited image CPU-model defaults from Packer `vm.cpu_model` metadata,
  with `vms.<name>.cpu_model` as the final stack override.
- Docker-aligned top-level `ps`, `rm`, `pause`, `unpause`, `tag`, `pull`,
  `push`, `login`, `logout`, and `rmi` commands, with Docker-valid grouped
  image forms. Local image tags can be created or moved without copying their
  immutable artifacts.
- Restart-mutable stack CPU and memory values that preserve machine identity
  and disk while using the existing guest-restart confirmation flow.
- Optional persistent TPM 2.0 per stack VM (`vms.<name>.tpm: {}`), backed by
  swtpm, with endorsement-key and platform certificates from one manufacturer
  CA per state directory. TPM state survives guest reboots, `vm stop`/`start`
  and daemon restarts, and is destroyed with the machine. `vm host setup
  --apply` installs `swtpm` and `swtpm-tools`, and `vm doctor` requires the
  `swtpm` emulator and its `swtpm_setup` and `swtpm-localca` tools. Where the
  distribution ships a `swtpm` AppArmor profile, host setup adds an owner-only
  local rule for the TPM log, PID file, and socket under `/run/user/<uid>` and
  reloads the profile, and `vm doctor` reports a missing rule. A TPM launch
  failure includes the launcher's stderr. A TPM is
  manufactured in a staging directory and committed only once its certificates
  exist, so an interrupted manufacture is retried rather than kept. The
  manufacturer CA swtpm creates is committed the same way, and a CA that has
  signed TPMs, or an operator's CA, is never replaced.
- Crash-recoverable named-volume creation and deletion, stable guest block
  identities, explicit `stack down --volumes` cleanup, and volume list/inspect
  output containing the absolute raw backing-file path.
- `vm device package build`, which compiles a native device's Go main package into
  the local package cache without a registry. The package's interface is
  generated from the device's setup callbacks; checked-in `device.json` files
  are no longer used. Devices are their own Go modules and compile against
  a device-only SDK embedded in `vm`, so no vmctl checkout or download is
  needed. Builds are cached like image builds, by a hash of the device's
  module directory with the SDK hash as an additional input, so stack
  `build` device declarations can use the same builder on every build and
  up, and a changed build output is applied like a changed image reference,
  with guest restart confirmation.
- `vm host setup --device-builds`, which installs a C compiler and a managed,
  checksum-verified Go toolchain matching `vm` for native device builds.
  `vm doctor` reports optional `cc` and `go` checks with the expected Go
  version.
- Optional guest host key verification: `ssh.strict-host-key-checking: true`
  in `.vm.cfg` makes `vm shell`, `vm cp`, and SSH command readiness probes
  verify guest host keys strictly against `ssh/identity.known_hosts` in the
  state directory, and fail closed when that file is missing. The default stays
  off: guest host keys remain unverified as before, and the file alone enables
  nothing.
- BMCs can insert two virtual media at once, an operating-system CD at
  bmc-mock's `Cd` drive and a configuration CD at its `ConfigCd` drive, and a
  Redfish one-time CD boot boots the inserted operating-system CD. A target
  holds at most two media; a third insertion requires an eject first. Each
  inserted medium has its own guest serial, stable when that medium is
  replaced; the first keeps the former single-medium serial. The BMC's record
  of which medium backs each drive lives on a named Podman volume, so
  recreating the bmc-mock container keeps both drives' media apart.
- During a one-time media boot, firmware can read the other inserted media,
  such as a configuration image: they follow the primary disk in the boot
  order for that boot only, so a later guest reset does not fall through to
  them. Normal boots keep media out of the boot order.
- Library test `bmc/companion-media` boots an inserted UEFI Shell CD once
  through Redfish and checks, before any operating system starts, that
  firmware connected the inserted configuration CD.
- Library test `bmc/media-container-recreation` recreates the bmc-mock
  container with both CDs inserted and checks that listing, replacing and
  ejecting `ConfigCd` leave the `Cd` medium in place.

### CLI changes

- **Create and list VMs.** `vm create` and `vm run` choose a unique random
  name when you omit `--name`. `vm ps` and `vm machine ls` show running and
  frozen VMs. Add `-a` to include stopped VMs.
- **Use the serial console.** `vm run` starts detached by default. Use
  `--attach` to open the console at startup, or `--detach` (`-d`) to select
  background mode explicitly. Type `~.` at the start of a line to leave the
  console and keep the VM running.
- **Manage several VMs.** Lifecycle commands work at the top level and under
  `vm machine`. Commands such as `vm stop web db` process targets in order.
  `vm inspect web db` returns a JSON array, and `--format text` prints a table.
- **Transfer and inspect images.** `vm push <tag>` uses the local tag as its
  destination when the tag includes a registry or the project sets a default
  registry. `vm image inspect` looks up local images by name or hash. Add
  `--remote` to inspect the registry. `vm login` contacts the registry before
  saving credentials. `vm image save` and `vm image load` are aliases for
  `vm image export` and `vm image import`.
- **Connect and publish networks.** `vm network disconnect` brings the
  guest link down while preserving the NIC and its MAC address. Reconnect
  it with `vm network connect`. `vm publish <network>` connects the host to
  a managed network. Tab completion for its first argument offers managed
  network names alongside `list` and `ls`. Networks, network links, and
  network pairs also accept `rm` to remove them.
- **Inspect devices and packages.** `vm device inspect` accepts an instance
  name, ID, or unique ID prefix. `vm device package` and `vm firmware package`
  manage reusable packages. Resource commands such as `vm device ls`,
  `vm image ls`, and `vm network ls` support `--format text` and `--format json`.
- **Use short or long flags.** Select a stack manifest with `--file` or `-f`.
  Image build, capture, pull, and import accept `--tag` or `-t`.
  Registry login accepts `--username` or `-u`.
- **Test the CLI on AMD64 or ARM64.** The `deploy-vmctl-vm` skill selects
  the development image for the host architecture. It configures the ARM64
  guest for nested virtualization and checks guest access to KVM on both
  architectures.

### Upgrade and compatibility

- This is the first supported release, so no earlier stable version requires a
  migration. State created by unreleased development revisions is not a
  supported upgrade source.
- For scripts that used `vm list` or `vm ls` to list every VM, use `vm ps -a`.
  Replace `vm destroy` with `vm rm`, `vm freeze`/`unfreeze` with
  `vm pause`/`unpause`, and `vm image delete` with `vm image rm` or `vm rmi`.
- Later 1.x state upgrades are forward-only and create a verified owner-only
  SQLite rollback point before migration. Whole-state-directory recovery
  remains operator managed.

### Fixed

- The native AST2600 I²C controller receives IPMB replies in packet-buffer
  mode with RX DMA disabled, including replies to secondary target addresses.
  The embedded patch changes the runtime build ID. Hosts rebuild native QEMU
  on their next `vm host setup --apply --native-devices`.

- `vm stack freeze` and `vm stack snapshot` accept an `--output` directory
  whose parent is a symlink to another directory or file system, and a stack
  deployed from a symlinked manifest. Before, the bundle was published and the
  command then failed its final directory sync with "path escapes from parent"
  (reporting that no bundle was published), and a retry failed because the
  output already existed. Bundle members and vmctl-managed machine, TPM and
  device files are still opened confined to their directory.
- The BMC `vm-bmc-virsh` shim accepts the virsh forms that newer bmc-mock
  revisions send at startup and for virtual media: plain `dumpxml power-target`
  (the live definition), `update-device`, and `attach-device` with `--config`,
  `--live`, or `--live --config`. Both definitions list bmc-mock's two empty
  CD-ROM drives, `Cd` at `sdb` and `ConfigCd` at `sdc`; `update-device` inserts
  or ejects the medium on either drive without touching the other, and
  attaching an empty drive changes nothing. Before, the plain `dumpxml` was
  rejected, so the Redfish service of such a bmc-mock exited at startup.
- The BMC `vm-bmc-virsh` shim accepts `boot-once-network power-target`, which
  arms a one-shot network boot directly, like a network-first `define` but
  without writing domain XML. The daemon already accepted the request; only
  the shim command was missing.
- The BMC virsh shim creates its media target record's directory
  (`/var/lib/vm-bmc-virsh`) when it is missing, so inserting or ejecting
  virtual media no longer fails in a BMC container that does not mount the
  `vm-bmc-virsh-media` volume. Keeping the record across container recreation
  still requires the volume.
- Imported images allocate version numbers from the receiving catalog, so
  replacing an image advances local history without colliding with the
  source's version number.
- x86_64 guests running under QEMU TCG default to its portable `qemu64` CPU
  model instead of the synthetic `max` model, while images and stacks can opt
  into `max` or another required CPU expression. The Ubuntu 26.04 integration
  image pins `qemu64` for boot readiness.
- Failed L1 compatibility runs retain bounded machine, console, cloud-init,
  and network diagnostics before teardown.
- QEMU no longer refuses to start a machine with a config drive, a NIC, and an
  inserted medium or data volume: volumes now follow every explicitly
  addressed PCI device, so automatic placement cannot take the NIC's slot.
- AF_VSOCK connections, such as `vm shell`, `vm cp`, and readiness and health
  probes, wait for the caller's deadline instead of failing after Linux's
  two-second connect timeout when the guest is slow to answer.

### Deprecated

- None.

### Removed

- Moved the DPF and NICo labs, the BMC/Redfish example, and the DPU and NICo
  library images to the vmctl-examples and vmctl-library repositories, and
  removed the core tests and standalone rigs that depended on them: the
  HostAgent topology (including its v25.10.1-to-v26.4.0 DMS upgrade case) and
  the DPU-image mlx5 rigs. The BMC library image and its power-control tests
  remain in core.

### Security

- No security fixes are carried from an earlier published version because
  1.0.0 is the initial release. Vulnerability reporting follows `SECURITY.md`.

### Known limitations

- Automatic host dependency installation supports Debian and Ubuntu on amd64.
- State upgrades are automatic and forward-only; 1.0 has no built-in backup or
  restore command.
- Direct VM and network runtime processes stop on user-manager teardown and
  host reboot and are not restarted automatically; lingering preserves them
  only across ordinary logout.
- Crash-safe replay of multi-effect BMC power requests is post-1.0 work.
