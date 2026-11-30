<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Reusable lab image library

Every publishable image owns a literal `build/` directory containing one
`Image.pkr.hcl`. The recipe declares its full logical name in `local.vm_name`
and its optional single parent in `local.vm_from`. An image that consumes files
outside its owning directory declares those library-relative paths in
`local.vm_input_paths`. An image that consumes repository source outside
`library/` declares normalized repository-relative paths in
`local.vm_repository_input_paths`. The standalone builder under
`tools/builder/` discovers those directories, validates the resulting parent
graph, calculates image input hashes, and assigns CI layers 0 through 6.
[`catalog.yaml`](catalog.yaml) retains
acceptance-test ownership and current workflow metadata; it does not define
image composition. The [durable library build contract](../docs/reusable-library.md)
defines discovery, dependency depth, names, and publication.

The Ubuntu root recipes follow the release image and its adjacent upstream
`SHA256SUMS` manifest together. Published roots are consumed by OCI manifest
digest; capability and L0 acceptance builds therefore receive a local parent
URL and checksum calculated by `vm`, rather than following a registry tag.

## Manual publication

Builds are only hermetic if you only reference files within your build directory.
Core hashes the selected build directory; planner metadata for other paths does
not extend that cache key. Stage every consumed source, script, configuration,
and imported artifact inside `build/` before invoking `vm image build`. Compile
image-owned binaries inside the recipe after cache lookup. Explicit managed
parents remain dependencies and must be built or pulled first.

The library build planner and core image builder share one deterministic input
hash implementation. The planner hashes the content, repository-relative path, and executable
mode of regular files in the image's owning directory, excluding `tests/` and
generated `output/` trees. It also hashes each explicitly declared
`local.vm_input_paths` and `local.vm_repository_input_paths` tree and the
calculated planner hash of the image's parent. The core builder's persisted
cache metadata instead records the resolved parent's immutable output image
hash, so rebuilding a changed parent invalidates a later child build.
The planner reports changes for that image and its descendants. Core cache
invalidation depends on staging consumed inputs inside the selected build
directory and on the resolved parent's output hash. DHCP, NAT, and PXE keep
their runtime payloads inside each image's build directory.

The Ubuntu roots and core network and development images publish
architecture-suffixed amd64 and arm64 variants. DHCP, NAT, and PXE share the
same runtime configuration contract across both architectures.

Planner, workflow, acceptance catalog, and general `vm` source changes are not
image inputs by themselves. When shared builder semantics materially change
the produced image, the shared build-input schema must be bumped so every
artifact is intentionally invalidated. Test directories instead feed a
separate test fingerprint together with the shared library-test harness and
every image the test consumes.

The planner prints the complete per-image input set and composite hash for
build logs and local diagnosis:

```sh
build/bin/library-builder --library-dir library inputs library/dhcp-amd64
build/bin/library-builder --library-dir library node library/dhcp-amd64 input-hash
```

NVCR uses one flat repository per image beneath the configured organization or
team. Nested logical names replace `/` with `--` in that repository segment;
flat names retain their existing spelling. Publication uses the mutable
`latest` tag deliberately. The GitHub workflow has only a manual dispatch
trigger, accepts one catalog image, and builds and publishes only that image.
It never expands the request into a matrix or recursively publishes parents.

Build in parent-first order. A child build pulls its parent's `latest` image
from NVCR, so that parent must already exist. Every library build requires a
host with usable KVM. The manual workflow stops before building on a TCG-only
builder. Automatic library publication must not be restored until its builder
nodes provide KVM.

To build and publish one image locally or through equivalent runner setup:

```sh
NVCR_REPOSITORY=nvcr.io/<organization>/<team> \
VM_INTEGRATION_LIBRARY_TAG=latest \
just library-publish dhcp-amd64 build-push
```

Build catalog images explicitly in parent-first order:

```sh
just library-list
just library-build ubuntu-26.04-amd64
just library-build vmctl-dev-amd64
just library-build dhcp-amd64
just library-build nat-amd64
just library-build pxe-amd64
# On an ARM64 KVM host, select the matching arm64 variants.
just library-build ubuntu-26.04-arm64
just library-build vmctl-dev-arm64
just library-build dhcp-arm64
just library-build nat-arm64
just library-build pxe-arm64
```

Run these commands on the prepared VM test host. Image builds never recursively
build or pull a missing parent; every image runs its checked-in recipe, and
`vm` resolves the recipe's `local.vm_from` from the selected image catalog.

Stacks consume the resulting library tags without attaching repository paths:

```yaml
version: "0.2"
name: lab
vms:
  gateway:
    image: library/nat-amd64:latest
    env:
      NAT_CIDR: {value: 10.77.0.0/24}
    allow_egress: true
```

The capability images consume these VM environment values on first boot and
reapply them on later boots:

| Image | Required VM environment | Purpose |
| --- | --- | --- |
| `library/bmc-amd64`, `library/bmc-arm64` | Redfish after binding a runtime power target | Include the pinned architecture-native `bmc-mock` application, startup service, and compiled virsh-to-vmd power shim; no runtime registry pull. |
| `library/dhcp-amd64`, `library/dhcp-arm64` | `DHCP_CIDR` | Configures a static service interface, serves offsets 10 through broadcast-minus-2, and forwards DNS through the configured upstream resolver. |
| `library/nat-amd64`, `library/nat-arm64` | `NAT_CIDR` | Configures a static internal interface, exposes a forwarding resolver on that address, and masquerades through the DHCP-configured uplink. |
| `library/tor-amd64`, `library/tor-arm64` | None until configured by a derived deployment | Preinstall stock FRR and generic IPv4/IPv6 forwarding; a site child owns BGP policy and fabric interfaces. |
| `library/pxe-amd64`, `library/pxe-arm64` | `PXE_CIDR` | Configures a static service interface and renders matching iPXE/autoinstall URLs. |
| `library/vmctl-dev-amd64`, `library/vmctl-dev-arm64` | None | Provides the current `vm` build on a doctor-verified, nested-KVM-ready 220 GiB host with Go, `just`, and `ripgrep`. |

The network images render their checked-in `netplan.yaml.tmpl` during the
cloud-init configuration hook. Defaults retain the catalog convention while
each address remains independently configurable:

| Image | Optional address overrides | Default |
| --- | --- | --- |
| `library/nat-amd64`, `library/nat-arm64` | `NAT_ADDRESS` | CIDR offset 1 with the CIDR prefix |
| `library/pxe-amd64`, `library/pxe-arm64` | `PXE_ADDRESS`, `PXE_GATEWAY`, `PXE_DNS_SERVER` | CIDR offsets 2, 1, and 3 respectively |
| `library/dhcp-amd64`, `library/dhcp-arm64` | `DHCP_ADDRESS`, `DHCP_ROUTER`, `DHCP_DNS_SERVER`, `DHCP_UPSTREAM_DNS_SERVER`, `DHCP_BOOT_SERVER` | CIDR offset 3, offset 1, the DHCP address, the router, and offset 2 respectively |

Rendered plans replace the root image's catch-all DHCP configuration. DHCP is
enabled only on the NAT uplink; NAT's internal interface and the PXE and DHCP
service interfaces remain static across lease activity and reboots.

Every library image must consume `VM_SSH_AUTHORIZED_KEY` on first boot and
atomically install it for the `vm` account. The `vm` tool owns this value: before
`vm create`, `vm run`, or `vm stack up` creates a machine, it ensures one
Ed25519 key pair beneath the selected state directory at `ssh/identity` and
`ssh/identity.pub`, then writes the public key to the machine config drive as
`VM_SSH_AUTHORIZED_KEY`. A stack declaration cannot override this
platform-owned value. Later starts, restarts, clones, and `vm shell` reuse the
same state identity, so users do not need to create, select, or pass SSH keys.

`vm image build` uses that same state identity for its Packer communicator and
injects the public key into the image under construction. This keeps personal
image builds immediately manageable while the library first-boot contract
replaces the build-time authorization with the identity belonging to the state
directory that runs the machine. The private key never enters the image,
config drive, or registry.

DHCP and PXE use the first non-loopback NIC as their internal network. NAT
identifies its uplink from the existing IPv4 default route, then uses another
non-loopback NIC as its internal network. If no default route exists, NAT falls
back to the first NIC as internal and the second as uplink. Set
`NAT_INTERNAL_INTERFACE` and `NAT_UPLINK_INTERFACE` to override that detection;
`PXE_INTERFACE` and `DHCP_INTERFACE` override the corresponding single-interface
detection.
Each configurable network image installs one shared oneshot dispatcher. On
later boots it reapplies the runtime environment, renders and applies its
netplan, restarts the relevant service, and emits one fresh readiness marker.

Library build hosts must expose usable KVM. Build and run the core arm64
variants on an ARM64 KVM host and amd64 variants on an x86_64 KVM host. The
DHCP, NAT, PXE, and vmctl-dev variants each inherit their matching Ubuntu 26.04
root. BMC also publishes both architectures. Catalogs remain host-local;
use image export/import or the registry workflow when another host needs an
image.

The [BMC layer](bmc/README.md) packages the built, pinned `bmc-mock` application,
its startup service, and the independent Go shim under
[`library/bmc/shims`](bmc/shims). Its build verifies the public source pin and
applies the readable VM-adapter patches under
[`library/bmc/bmc-mock`](bmc/bmc-mock). A deployment declares `power_target` and
can override the default hardware profile, role, instance index, and firmware
metadata. First boot starts the preloaded application without a registry or
additional image layer. A missing container or target binding fails startup.
The service bind-mounts the
static shim into the pinned `bmc-mock` container as its `--virsh-path`. The
shim calls vm's existing AF_VSOCK protocols directly and supports only the
bounded power, boot-order, and standard read-only `Cd` and `ConfigCd` surfaces required
by the modeled hardware. It does not interpret DPF firmware requests or expose
an arbitrary machine selector, state path, QMP socket, or general daemon API.
Suspend, resume, and NMI are not part of this layer's contract.

On x86_64, the ARM root recipe and `vm` runtime use `cortex-a72` as the default TCG
CPU. QEMU 10's synthetic `max` CPU can leave AAVMF spinning before disk boot;
an explicit CPU selection is still honored. The ARM root gives its SSH
readiness probe 30 seconds per attempt so the same image remains usable when a
native host falls back to slower TCG. Both Ubuntu 26.04 roots rely on the
distribution's runtime-generated `sshd-vsock.socket` instead of carrying a
second socat bridge for guest management.
The Ubuntu 24.04 ARM root supplies `vm-vsock-ssh.service`, a socat bridge to
local SSH, because that release does not generate the vsock socket.

## Image tests

Library tests belong to the image that owns their contract. The catalog maps
each case to its ordinary `vm.yaml`, assertion-focused `test.sh`, and image
dependencies. The shared runner validates and starts the stack, runs assertions, and
always tears the stack down. A case may also provide `prepare.sh` to build a
test-owned fixture and export its Packer input before stack validation and
startup. A `requires-power-daemon` marker asks the runner to provide the
host-wide BMC power listener when the ambient daemon does not already own it.
Those cases send VM commands to that same daemon so a second reconciliation
scheduler cannot hide blocked power operations. Other cases use an isolated
command-only daemon.

For example, a case directory contains:

```text
library/network/pxe/tests/services/
├── vm.yaml
└── test.sh
```

List and run cases from the repository root:

```sh
just test-library-list
just test-library bmc/redfish-power
just test-library network/pxe/services
just test-library network/dhcp/arm64/leases
just test-library network/nat/arm64/gateway
just test-library network/pxe/arm64/services
just test-library roots/ubuntu-26.04-arm64/boots
just test-library agents/vmctl/host-ready
```

Tests use images already present in `.state` by default. Select another local
catalog with `VM_LIBRARY_TEST_STATE_DIR`. Set
`VM_LIBRARY_TEST_KEEP_FAILED=1` to retain a failed stack and its runtime logs
for diagnosis; clean up that exact stack through `vm stack down` afterward.
Service-dependent cases run named readiness tasks with a 120-second default
bound. Set `VM_LIBRARY_TEST_SERVICE_TIMEOUT_SECONDS` to a positive number of
seconds when software emulation needs a different bound. A failed readiness
task reports the unit state, status, and recent journal lines. Set
`VM_LIBRARY_TEST_DIAGNOSTICS_DIR` to retain an owner-only failure bundle with
the test output, daemon logs, QEMU logs, and stack status; CI uploads that
bundle for failed library tests before removing per-run state.
Ephemeral sockets default to a short owner-only directory under `/tmp`; set
`VM_LIBRARY_TEST_RUNTIME_PARENT` to another short, absolute, owner-writable
directory when `/tmp` is unsuitable.
To pull a missing `latest` image explicitly from the registry, supply the
registry inputs and opt in:

```sh
NVCR_REPOSITORY=nvcr.io/<organization>/vm-integration \
VM_INTEGRATION_LIBRARY_TAG=latest \
VM_LIBRARY_TEST_PULL=1 \
VM_LIBRARY_TEST_STATE_DIR=.state/library-test-network-stack \
just test-library network-stack
```

Each catalog image retains a focused local acceptance case.
The BMC case derives a fixture image from `library/bmc-amd64`, preloads a local
Redfish contract container, pairs it with an amd64 target, and verifies that an
authenticated `ForceRestart` changes the target guest's boot ID through the
production service runner and packaged virsh shim. That power-adapter fixture remains separate from the real application check.
The ARM64 boot case and `bmc/tests/standalone/run.py` exercise the application
preloaded in the library image directly, including target authorization and
registry-free startup.
The separate `network-stack` composition case proves DHCP, NAT, PXE, DNS, and
HTTP interoperability across standalone images. Run these checks explicitly
with `just test-library`; the manual GitHub publication workflow builds and
pushes one image and does not run the old automated acceptance matrix. The
primary `getting-started` example and the core `simple-pxe` case may consume
the recipes.
