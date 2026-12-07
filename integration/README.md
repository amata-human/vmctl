<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Functional acceptance and host compatibility

The integration harness has two intentionally separate suites:

- **L0 functional acceptance** runs complex VM, image, network, stack, and
  power-control behavior directly on dedicated amd64 hosts.
- **L1 host compatibility** boots one clean VM for each selected operating
  system and verifies that `vm` can prepare it, diagnose it, start its user
  daemon, and serve one read-only command.

Functional behavior is not multiplied across the operating-system matrix.
The compatibility suite never builds or boots an L2 guest.

The standalone [stack image publishing workflow](tests/stack-publishing/README.md)
tests format 0.7 build, publish, and source-free deployment inside a disposable
development VM with nested KVM. It is separate from the default L0 cases.

## L0 functional acceptance

The default cases are:

| Key | Contract |
| --- | --- |
| `project-config` | Load a checked-in `.vm.cfg` by walking upward from an explicit state directory and deliver its log level to the daemon. |
| `simple-pxe` | Build and provision a workload through the reusable PXE topology. |
| `command-pxe` | Arm PXE once through an authenticated Redfish BMC, install a network image, and prove the next restart returns directly to disk. |
| `oci-registry` | Run scaled legacy-layer and split-v3 round trips against an official Distribution server in a registry VM. |
| `registry-transfer` | Push and pull an incompressible 4 GiB + 1-byte image layer through a registry VM, verifying the v3 layer becomes two OCI blobs. |
| `power-control` | Exercise authenticated BMC power state, restart, off, and on behavior. |
| `dynamic-network-attachments` | Attach, reconcile, detach, and reattach live guest NICs. |
| `network-export` | Export and recover a managed host-network link through real iproute2. |
| `stack-network-link` | Carry guest traffic across stack-owned external network links. |
| `network-pairing` | Pair independent state directories and carry guest traffic over WireGuard/VXLAN. |
| `devices` | Use `devices/simple` to verify native PCI interrupts, acknowledgement, local/TCP pairing and restart. |

Set `VM_INTEGRATION_PXE_POWER_POLLING=1` when running `command-pxe` to
exercise the 21-machine ForceOff → one-shot PXE → On regression. This variant
starts 18 additional one-vCPU, 512 MiB peers. It polls `vm ps --all` every
two seconds and BMC power state every five seconds, checks both power operations,
and requires a PXE request at the tower before accessing the target again.

Each case runs in its own CI job and uses
`integration/.state/<run-id>/<test>/` for VM state. The suite requires
vhost-vsock and TUN devices. It uses KVM when the host exposes a usable device
and otherwise runs the same cases with QEMU TCG. `stack-network-link`,
`network-pairing` and `devices` are annotated as requiring KVM in CI. The acceptance
runner checks the actual acceleration, logs a warning, and skips those cases
before starting its daemon when the assigned host uses TCG. Under KVM they run
normally and every failure remains blocking. This is a temporary runner
constraint, not a relaxation of their acceptance contract.
Cases that build bootable images pull the published
`library/ubuntu-26.04-amd64` root by OCI manifest digest and build their
test-owned QCOW layer from that local parent. The
registry-transfer case uses that root for its registry VM and builds a
test-only, incompressible raw transfer layer of exactly 4 GiB + 1 byte through
the repository-built CLI. It requires at least 24 GiB of free host storage.
The separate oci-registry case runs the pinned official Distribution binary in
its registry VM and uses small fixtures to verify server compatibility without
starting a registry container on the L0 host.
No case follows an NVCR tag or downloads the Ubuntu cloud image independently.

Local library tags retain their `library/` namespace. NVCR repositories are
flat beneath the configured organization or team, so publication maps those
tags to names such as
`${NVCR_REPOSITORY}/library-ubuntu-26.04-amd64:${VM_INTEGRATION_LIBRARY_TAG}`
and `${NVCR_REPOSITORY}/library-dhcp-amd64:${VM_INTEGRATION_LIBRARY_TAG}`. Current
manual publication sets `VM_INTEGRATION_LIBRARY_TAG=latest` and builds one
selected image at a time. Parent images are pulled from their `latest` tags,
so callers publish in parent-first order. All library builds must run on a
KVM-capable host; the manual GitHub workflow rejects its assigned builder when
only TCG is available.

The manual workflow's image choices are a subset of this catalog.

Run one case or the complete default suite on a prepared host after configuring
NVCR credentials, the repository, and the published root digest:

```sh
just test-acceptance-list
NVCR_REPOSITORY=nvcr.io/<organization>/vm-integration \
VM_INTEGRATION_LIBRARY_ROOT_DIGEST=sha256:<manifest-digest> \
just test-acceptance simple-pxe
```

Use `all` in place of `simple-pxe` for the complete default suite. The library
publisher prints the root manifest digest; supply that exact value to L0 so
acceptance cannot race or silently move to another root image.

Until the CI runner pool provides KVM, validate the KVM-required cases
together on a prepared KVM host before merging changes that affect their paths:

```sh
NVCR_REPOSITORY=nvcr.io/<organization>/vm-integration \
VM_INTEGRATION_LIBRARY_ROOT_DIGEST=sha256:<manifest-digest> \
just test-acceptance "stack-network-link network-pairing"
```

The `devices` case additionally requires the native QEMU frontend to be built
and placed in PATH before the acceptance daemon starts. CI prepares it for that
job. See [core device acceptance](tests/devices/README.md) for local preparation
and an exported-image option. Its local and TCP stacks are owned by
`integration/tests/devices` and both use the simple broadcast interrupt model.

The runner starts an isolated command-only daemon for the run. Setup,
validation, and destruction remain owned by each test directory. Set
`VM_INTEGRATION_KEEP_FAILED=1` to retain a failed topology during local
diagnosis.

## L1 host compatibility

The compatibility matrix contains Debian 13, Ubuntu 22.04, Ubuntu 24.04,
Ubuntu 26.04, and Rocky 10.2. Each matrix cell performs this sequence:

1. Boot the selected minimal L1 image and verify its release identity.
2. Copy the repository-built `vm` binary into the L1 host.
3. Run `vm host setup --apply --user-id 1000`.
4. On Debian 13 and Ubuntu 24.04, run setup with `--native-devices`, then
   reapply with `--native-devices --skip-deps` to verify and reuse the build.
5. Run `vm setup` and `vm doctor` twice.
6. Verify `vm-daemon.service` is active.
7. Run `vm network list` through the daemon.

Native setup compiles and verifies both QEMU guest architectures through the
installed `vm` command, without a source checkout in L1. These two cells allow
90 minutes per native setup invocation for TCG runners; default setup retains
its existing deadline. All five cells run on NVIDIA runners after pushes to
`main`. L1 is separate from the required pull-request and merge-queue checks;
it does not run on PRs, merge queues, schedules, or manual dispatch.
L0 device acceptance covers actual native device launches.

Debian and Ubuntu begin without the runtime dependency set, so host setup must
configure the Packer repository and install all required packages. Rocky is a
documented manual/best-effort host: its compatibility image provides the
equivalent packages and the harness passes `--skip-deps` without claiming DNF
support in `vm host setup`.

Host setup requires vmctl's pinned, checksum-verified passt release. When the
versioned executable is already installed, setup validates that it is a regular
executable and reuses it. L1 CI builds that release in a container matching the
target OS and stages it before setup, avoiding source compilation under TCG.
Without a staged executable, host setup builds the pinned release on the host.

The Debian and Ubuntu L1 images contain only the boot, SSH/vsock, network,
sudo, and user-manager plumbing needed to reach that sequence; Rocky adds its
manually managed dependency set. Compatibility does not copy integration tests,
invoke Packer, build or import a guest image inside L1, create a network, or
launch an L2 VM.

Published images use these flat references:

```text
${NVCR_REPOSITORY}/debian-13:${VM_INTEGRATION_TAG}
${NVCR_REPOSITORY}/ubuntu-22.04:${VM_INTEGRATION_TAG}
${NVCR_REPOSITORY}/ubuntu-24.04:${VM_INTEGRATION_TAG}
${NVCR_REPOSITORY}/ubuntu-26.04:${VM_INTEGRATION_TAG}
${NVCR_REPOSITORY}/rocky-10.2:${VM_INTEGRATION_TAG}
```

Run one base or the complete matrix after configuring those environment
variables and registry credentials:

```sh
just test-compat-list
just test-compat ubuntu-24.04
just test-compat all
```

Set `VM_INTEGRATION_USE_LOCAL=1` to consume images previously built with:

```sh
just --justfile integration/Justfile build
```

All image builds and L1 lifecycle operations go through the repository-built
`vm` CLI. Compatibility runs directly on the prepared host. QEMU and passt
are launched directly; their lifetimes are independent of the VM daemon.
The harness isolates its daemon socket and configuration in per-run directories
and does not need a systemd user manager. CI installs `vm` and
`vm-integration-result` into PATH. Main pushes publish changed image inputs
through the launcher container before the compatibility matrix consumes the
published images on NVIDIA runners. KVM accelerates the L1 guest when the host exposes a usable device; otherwise the same compatibility
sequence runs with QEMU TCG. The Ubuntu 26.04 root image pins the portable
`qemu64` model in image metadata. Rocky 10.2 pins `max` to provide its required
x86-64-v3 feature baseline. Each L1 child inherits its root CPU model.

Before tearing down a failed L1 guest, the harness retains its machine
inspection, serial console, host-network inventory, and a bounded best-effort
guest report containing cloud-init, boot-journal, address, and route state.
These files are stored beside the compatibility result manifests under
`integration/.work/<run-id>/results/<base>--diagnostics/` and are included in
the per-base CI artifact.

## Focused cases outside the default suites

The `k8s-vm-runtime`, `network-pairing-multihost`, and `release-install`
definitions remain checked for syntax and stack validity but are not part of
either default matrix. They depend on specialized topology or release-artifact
orchestration that must be redesigned for direct hosts before becoming
automated L0 acceptance. In particular, the single-host pairing case does not
claim genuine multi-host qualification.

## Validation and results

Validate definitions, stack files, launcher ownership, and the two harness
contracts without booting a VM:

```sh
just check-acceptance
```

Per-run logs and result manifests are written under
`integration/.work/<run-id>/`; VM catalogs and owned artifacts are written
under `integration/.state/<run-id>/`. Each workflow uploads the corresponding
`results/` directory before deleting its exact per-run work and state roots.

To hard-reset a local integration environment, including retained stacks and
machines, image catalogs, network runtime, cached build state, downloaded
builder caches, builder output directories, manifests, logs, and results, run:

```sh
just clean-integration
```

This cleanup is intentionally destructive. Do not run it concurrently with an
integration build or acceptance run. If managed runtime cleanup fails, the
command preserves the integration work and state directories so the failed
operation can be inspected and retried.

L0 records use topology `l0-host` and L1 records use topology
`l1-compatibility`. Both report the detected `kvm` or `tcg` acceleration.
Manifests record the source revision and `vm version --format json` output used
by the run.

## Passt MTU regression

On a prepared, disposable KVM host with `library/tor-amd64:latest` and
`library/ubuntu-26.04-amd64:latest` in its image catalog, run:

```sh
python3 integration/passt-mtu/test.py /tmp/passt-mtu-results /path/to/test-state
```

The test uses `vm` from `PATH` (or the `VM` environment variable), creates a ToR
and a host, and downloads 10 MB of HTTPS data through ToR masquerading to a
client namespace behind a 1300-byte bridge/veth path. It requires public access
to `speed.cloudflare.com`. Both images need `curl`, `tcpdump`, `ethtool`, and
`ip`; the ToR also needs `nft`. Packet captures and command logs remain in the
results directory. The test removes its stack, including on failure. Use a
dedicated state directory without another stack named `passt-mtu`.

This reproduces SLIRP's lost SYN MSS through ToR NAT: returning packets exceed
the forwarding interface's MTU and the download stalls. Passt must complete the
full payload at MTU 1300 without guest MSS-clamping rules.
