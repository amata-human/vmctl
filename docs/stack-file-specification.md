<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Stack file specification

Specification version: 0.7 (native devices are a prototype)

Status: accepted description of the current implementation

This document is the normative field reference for files consumed by
`vm stack`. The [YAML stacks guide](yaml-stacks.md) explains lifecycle and
operator workflows; this specification defines the accepted document shape,
defaults, normalization, and reference rules.

A stack is a host-local declarative slice of a lab. The stack `name` identifies
ownership within the selected state directory; it is not a global lab or host
placement identity. Cross-host network pairing is intentionally outside this
schema. Each host applies its own stack and pairs an existing local network
through the `vm network pair` workflow described in
[lab-model.md](lab-model.md).

Stack files using devices declare version 0.5, 0.6, or 0.7.
Format 0.6 adds an explicit empty NIC list for guests without ordinary network
attachments. Format 0.7 adds registry-backed VM image references and deployment
without VM build sources. Formats 0.1 through 0.6 remain supported, and an omitted version
remains legacy format 0.1
throughout the 1.x release line. `vm stack config` emits the effective explicit
quoted marker. Numeric, blank, malformed, and unsupported versions fail before
state access, environment resolution, image builds, or runtime mutation.

## Document rules

A stack file is one YAML document whose root is a mapping. The parser rejects:

- unknown fields at every defined mapping;
- duplicate YAML keys;
- YAML anchors and aliases;
- additional YAML documents; and
- implicit YAML conversion of declared string fields from numbers or booleans.

At least one image, network, volume, device, or VM must be declared. Top-level images exist
only in format 0.1. Map iteration order has no
semantic meaning. List order is meaningful where this specification says so.

`vm stack validate` parses, normalizes, and validates the file without changing
managed state. `vm stack config` emits the normalized form, including defaults
applied by the stack parser and absolute resolved paths. Neither command
resolves guest environment references.

## Complete shape

This example shows the format 0.4 resource types and main nested forms.
Formats 0.5 through 0.7 additionally support the native devices described below. It
is illustrative; values remain subject to the rules in the following sections.

```yaml
version: "0.4"
name: lab

volumes:
  database-data:
    size: 40GiB

networks:
  admin:
    mtu: 1500
    options:
      forward-lldp: true
    link:
      interface: admin-uplink
  fabric:
    external: true
    name: shared-fabric

vms:
  database:
    image: lab/node
    volumes:
      database-data:
        source: database-data
        read_only: false

  controller:
    image:
      tag: lab/controller
      build:
        path: ./images/controller
        args:
          ROLE: controller
    arch: x86_64
    accelerator: auto
    smbios:
      manufacturer: Example
      product: Controller
      serial: CTRL-001
    volumes:
      default:
        controller: nvme
    nic_model: virtio-net-pci
    firmware: ./firmware/OVMF.fd
    cpus: 4
    memory_mib: 4096
    nics:
      - network: admin
        ip: 10.20.0.10/24
        mac: "02:00:00:20:00:10"
      - network: fabric
    allow_egress: true
    publish:
      - host_port: 8443
        guest_port: 443
        protocol: tcp
    env:
      ROLE:
        value: controller
      DEPLOY_TOKEN:
        valueFrom:
          env: LAB_DEPLOY_TOKEN
    wait_ready: true
    ready_timeout: 30m
    probes:
      version: 1
      readiness:
        provider: ssh
        user: ubuntu
    depends_on:
      - database
    power_target: database
```

## Top-level fields

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `version` | string | yes for 0.2, 0.3, 0.4, 0.5, 0.6, and 0.7; no for legacy 0.1 | `"0.1"` when omitted | Stack format version. Accepted explicit values are the quoted strings `"0.1"`, `"0.2"`, `"0.3"`, `"0.4"`, `"0.5"`, `"0.6"`, and `"0.7"`. |
| `name` | string | no | directory name containing the stack file | Stable stack ownership name. It must not be blank. |
| `images` | mapping of image tag to image | 0.1 only | empty | Legacy locally buildable image declarations. It is rejected in 0.2, 0.3, 0.4, 0.5, 0.6, and 0.7. |
| `networks` | mapping of local name to network | no | empty | Owned networks or aliases for external networks. |
| `volumes` | mapping of local name to volume | no; 0.4, 0.5, 0.6, and 0.7 only | empty | Persistent stack-owned raw block volumes. |
| `devices` | mapping of local name to device | no; 0.5 through 0.7 only | empty | Native device declarations requiring exactly one of `image` or `build`. |
| `vms` | mapping of local name to VM | no | empty | Machines managed by the stack. |

The source path is not a YAML field. Relative paths are resolved from the
directory containing the stack file, not from the caller's working directory.

## Images and builds

In formats 0.2 through 0.7, `image` is either a string reference or a build
mapping. Formats 0.2–0.6 require string references to resolve locally. Format
0.7 also accepts registry tags and manifest digests that `up` can pull when
missing from the local catalog:

```yaml
vms:
  cached:
    image: registry.example/team/base

  local:
    image:
      build:
        path: ./images/local
        args:
          RELEASE: "26.04"
```

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `tag` | string | no | `<stack-name>/<VM-key>` | Catalog tag assigned to the built image; in 0.7, an explicit registry reference also names its publishing destination. |
| `build` | mapping | yes in the mapping form | none | Packer build definition. Use the string form when no local build recipe is declared. |
| `build.path` | string path | yes | none | Directory containing `Image.pkr.hcl`. In 0.7, its existence is checked only when building. |
| `build.args` | mapping of string to string | no | empty | Non-confidential Packer variables supplied to this build. |

Relative build paths become absolute during normalization. An omitted `tag`
is inferred exactly as `<stack-name>/<VM-key>`. In formats 0.2–0.6,
`vm stack config` emits that inferred tag explicitly. Format 0.7 preserves its
omission and emits the effective stack name, so the inferred name stays local
even when the stack name resembles a registry hostname. The default prevents
accidental sharing. To share one
built image among multiple VMs, give each mapping the same explicit tag and an
identical normalized `build.path` and `build.args`. Conflicting definitions for
one tag are rejected. `vm stack build` builds each unique tag once and accepts
either a buildable image tag or VM key as an optional target. Builds whose
inputs match the current tagged image use the core image cache; pass
`vm stack build --no-cache` to force every selected inline build.

Build argument names contain ASCII letters, digits, and underscores, begin
with a letter or underscore, and must not begin with the reserved `vm_`
prefix. Values must be YAML strings, including values that look numeric or
boolean. Build arguments are not a secret transport; use them only for
non-confidential artifact configuration.

`vm stack up` in formats 0.2 through 0.6 never invokes Packer. It resolves every referenced
image first and reports all missing tags and their VM consumers before runtime
reconciliation or stack resource mutation. Run `vm stack build` first, or use
the explicit `vm stack up --build` form to build every inline definition before
deployment. Add `--no-cache` to that explicit form when every inline build must
run. Even with `--build`, a missing string-form image fails before any
inline build starts.

Every recipe may declare its direct parent through `local.vm_from`. The parent
must already exist in the selected local catalog. Stack operations do not
discover, recursively build, or pull parents; the missing-parent diagnostic
instructs the operator to build or pull it.

### Format 0.7 image publishing

Format 0.7 retains the image string and build mapping shapes. Explicit registry
references are canonicalized, including an omitted tag becoming `:latest`.
The full registry, repository, and tag or manifest digest are the local catalog
name. Unqualified names and VM image hashes remain local; stack operations do
not apply `default-registry` to them. A build output must use a tag, not a
manifest digest. An omitted mapping tag still becomes `<stack-name>/<VM-key>`.

```yaml
version: "0.7"
name: demo
vms:
  controller:
    arch: arm64
    image:
      tag: registry.example.com/team/controller:v1-arm64
      build:
        path: ./images/controller
```

`vm stack push` publishes declared VM build outputs to those exact references.
It validates every selected destination and resolves all selected local images
before the first upload, then publishes those immutable versions. An inferred
or local-only build tag is rejected. Image-only entries are reported as skipped.
`vm stack pull` fetches registry-backed VM images, including entries with build
recipes, and records their complete canonical references as local names.
It also pulls remote `devices.*.image` packages for the host and
`vms.*.firmware.image` packages for each guest architecture. Without VM keys,
all declared remote device packages are included, even if unattached; with VM
keys, only their device and firmware dependencies are included. Shared package
references transfer once per required platform. Explicit pulls check the registry
even for cached packages; digest references retain their exact identity. Local
device source directories and firmware paths are not downloaded or built.
Package transfers report their kind, reference, digest, and architecture.
`--replace` applies to VM image tag conflicts; package caches retain immutable
versions while updating their reference to the fetched version.
Local-only entries are reported as skipped. Both commands require format 0.7,
accept optional VM keys, deduplicate shared references, never build or capture
running VMs, and report completed transfers if a later transfer fails.

Plain `vm stack up` defaults to `--pull missing` in 0.7: reuse a locally
available VM image and pull only after a confirmed local absence. Authentication,
permission, transport, verification, and architecture failures remain errors.
There is no implicit VM image build fallback. All required VM images are acquired
and checked before runtime resources are created. Cached images may remain after
a failure. `--pull never` disables automatic VM image acquisition. Older formats
retain their existing behavior and reject `--pull missing`.

With `stack up --build`, missing registry-backed image-only dependencies are
acquired before explicit builds. VM build-directory and `Image.pkr.hcl`
existence are checked by `stack build` and `up --build`; ordinary `up`, `config`,
`validate`, `push`, and `pull` do not require those sources in 0.7. Paths must
still be nonempty, argument syntax and conflicting build checks remain strict,
and runtime assets retain their existing requirements. This relaxation applies
to VM image recipes, not native device builds or firmware assets.

Explicit `stack pull` checks the registry even when a local image exists;
`--replace` permits a changed tag to advance while preserving local history.
`stack push --replace` similarly permits replacing a remote tag. `latest` has
no special refresh policy. A pull or build never replaces an existing VM disk:
a subsequent `up` detects image drift and requires recreation under the normal
stack rules. Use versioned tags for repeatable deployments. A registry manifest
digest is distinct from the VM image hash, and `arch` checks compatibility
rather than selecting an image from a multi-architecture index.

### Format 0.1 images

Each `images` key is the image tag produced by its build. Empty tags are
invalid.

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `build` | string path | yes | none | Packer build directory. It must exist and contain a regular `Image.pkr.hcl` entrypoint. |

Relative `build` paths become absolute during normalization. A 0.1 VM may name an
image already present in the catalog without declaring it under `images`.
`vm stack build` only builds declared images. `vm stack up` builds a declared
image when it is missing, but does not rebuild one that already exists. A
recipe may declare its direct parent through `local.vm_from`; that parent must
already exist in the selected catalog. Stack operations never recursively
build or pull it. Format 0.1 has no stack field for image build arguments.

## Networks

Each `networks` key is the local name used by VM NICs.

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `name` | string | for external networks | local map key | Actual managed-network name. It permits a local alias for an external network. |
| `mtu` | integer | no | `1500` for owned networks | Owned-network MTU, from 576 through 65535. |
| `options` | mapping | no | all options disabled | Owned-network options, supported in formats 0.1–0.7. Rejected with `external: true`, including an empty mapping. Unknown options are rejected. |
| `options.forward-lldp` | boolean | no | `false` | Forward LLDP frames destined to `01:80:c2:00:00:0e` on the network bridge and any managed host-link bridge. |
| `external` | boolean | no | `false` | When true, use an existing managed network and never create or delete it. |
| `link` | mapping | no; 0.3, 0.4, 0.5, 0.6, and 0.7 only | no link | Connect this owned network to one existing Ethernet interface in the current network namespace. Rejected with `external: true`. |
| `link.interface` | string | yes when `link` is present | none | Existing Linux interface name of 1–15 characters. |

Formats 0.3, 0.4, 0.5, 0.6, and 0.7 validate every declared link target before creating any stack
resource. Targets must satisfy the [managed network-link contract](network-links.md):
they are up, unnumbered Ethernet endpoints at the network MTU with no foreign
master. Interface names cannot be repeated across the stack because that would
merge independent L2 domains.

Network options persist with the owned network. Changing the effective value
of `options.forward-lldp`, including removing it when it was enabled, requires
`stack down` before the network can be recreated. Omitting `options`, using an
empty mapping, and setting `forward-lldp: false` are equivalent for owned
networks. Normalized output renders an explicitly declared options mapping
with `forward-lldp: true` or `forward-lldp: false`. Existing stack files need no
migration, and existing networks keep forwarding disabled. External references
retain the existing network's options without configuring them.

`stack up` creates missing owned networks, converges every declared link, and
only then creates or starts machines. Link intent is immutable after the owned
network exists: adding, changing, or removing `link` requires `stack down`
first. An imperative or foreign-stack link is never adopted. `stack down`
removes stack-owned links before their networks and preserves every external
interface.

An undeclared NIC network is also an external reference: validation accepts it
without reading state, and `stack up` requires a managed network of that name to
exist before mutation. An explicit `external: true` declaration is needed only
to use an alias or to make the dependency visible in the file.

## Volumes

Format 0.4 introduces stack-owned persistent block volumes:

```yaml
version: "0.4"

volumes:
  data:
    size: 40GiB

vms:
  node:
    image: lab/node
    volumes:
      default:
        controller: nvme
      data:
        source: data
        read_only: false
        controller: nvme
```

Each top-level key is a non-empty stack-local name without `/`. `size` is a
required string containing a positive integer followed by `KiB`, `MiB`, `GiB`,
or `TiB`. It is normalized to bytes in managed state. Changing the declared
size after creation is rejected; resize is not supported.

`stack up` creates an owner-only sparse raw block image under the selected
state directory and exposes it through the controller selected by its VM
attachment.
The volume is unpartitioned and unformatted. Vmctl never partitions, formats,
checks, or mounts it; guest policy owns all filesystem behavior. The stable
volume serial is the first 20 hexadecimal characters of its UUID; virtio
attachments expose it as `/dev/disk/by-id/virtio-<serial>`. NVMe attachments
use the same serial, with the guest NVMe driver determining its device path.

The VM `volumes` mapping configures disk attachments by local binding name.
Names must be non-empty strings without `/`. The reserved `default` binding
configures the implicit primary disk supplied by `image`; it accepts only
`controller`, defaulting to `virtio-blk-pci`. Omitting `volumes.default` or using
`default: {}` keeps that primary disk and its default controller. It does not
create a named volume. `source` and `read_only` are not accepted on `default`.
Changing its effective controller requires VM recreation.

Other bindings require `source`, naming a top-level volume, and accept optional
`read_only` (default `false`) and `controller` (default `virtio-blk-pci`). Both
attachment types accept `virtio-blk-pci` or `nvme`. The controller belongs to the
attachment; reattaching a retained volume can select a different controller
without changing its backing image. Top-level volume definitions contain no
controller. A top-level volume named `default` can still be attached through a
different binding name using `source: default`.

Mapping entries are processed in binding-name order, independent of YAML key
order. Retained attachments keep their saved PCI positions; new attachments
use the first available positions. Binding names select YAML entries; backing
volume identities continue to identify named attachments in managed state.
A volume may be attached to exactly one managed machine at a time, including
in read-only mode. Changing named attachments, their read-only mode, or their
effective controller requires a machine restart.

Existing ordered list-form `volumes` and the former `disk.controller` primary
setting remain accepted. Normalization preserves legacy lists and their order;
with a legacy list, `disk.controller` is also preserved. Otherwise the primary
setting is emitted under `volumes.default`. Specifying both `disk` and
`volumes.default` is rejected, even if they request the same controller. To
migrate a list, choose a binding name for each existing `source` and add the
optional `default` entry. Named attachments still require format 0.4 or later;
the primary override is supported in every existing format.

Named volumes survive machine deletion and ordinary `stack down`. The explicit
`stack down --volumes` or `stack rm --volumes` form removes all volumes owned
by that stack after its machines are destroyed. `vm volume ls` and
`vm volume inspect` expose the absolute backing-file path. An operator may use
that raw file with host block tooling only while the volume is detached; Vmctl
does not perform or coordinate host mounts. `vm volume rm` refuses an attached
volume.

## Native devices (0.5–0.7 prototype)

A top-level `devices.<name>` mapping requires exactly one of these string fields:

- `image`: an OCI device reference with an explicit registry host, such as
  `nvcr.io/<org>/<team>/device-simple:1.0.0`. Tags and digests are accepted;
  an omitted tag defaults to `latest`. Stack build and up use the local cache
  or pull the host platform's package when absent. The created device identity
  retains its manifest digest while the declared reference is unchanged, even
  if that registry tag moves. Changing the declared reference stages an update
  applied by `stack up` after guest restart confirmation.
- `build`: a directory resolved relative to the stack file, containing the
  device's Go main package within the device's own Go module. Stack build and
  up build it into the local package cache on every run, against the device
  SDK embedded in `vm`, reusing the cached package while the module is
  unchanged; the device's interface comes from its setup
  callbacks. The created device identity retains its package digest while the
  build output is unchanged. A changed build output or directory stages an
  update applied by `stack up` after guest restart confirmation, like a changed
  `image` reference. Devices created by earlier versions keep their artifact
  until their build output changes.

Device names and local binding names contain 1–64
ASCII letters, digits, `_`, `.`, or `-`, starting with a letter or digit.

A declaration also accepts optional `parameters`, a mapping of nonempty string
keys to string values. It defaults to empty and belongs to the shared device,
not an individual VM attachment. Values are passed unchanged to the device's
`Setup.Parameter(name)` accessor. The device owns value validation. Parameters
are applied through `stack up`: changing or removing values restarts all
attached VMs together. The catalog switches only after every attachment is
stopped, then VMs start in dependency order. A failed stop leaves the saved
parameters unchanged. Existing devices migrate with empty
parameters and preserve their firmware state.

```yaml
devices:
  mlx5nic-1:
    build: ../../devices/mlx5/cmd/mlx5-direct
    parameters:
      mac: "02:00:00:01:00:02"
```

`vms.<machine>.devices.<binding>` contains required string fields `source` and
`port`, and optional strings `pci_address` and `network`. `source` must name a top-level
declaration; `port` must name an interface in that ABI 2 device manifest.
A descriptor requires at least one named port. For native PCI devices, the selected port
determines the attachment's PCI identity and BAR layout. A port may be bound once across
the stack. Native PCI attachments are supported on x86_64 q35 and aarch64 virt VMs.
`network` names a network declared in the top-level `networks` mapping and
connects that attachment's declared Ethernet uplink. The device package must
declare network support for the selected port. Unknown networks and unsupported
ports are rejected before VM creation. Omission or an empty string creates no
direct uplink; existing device stacks keep their behavior. Each managed network
may occur only once per VM, including ordinary NICs and device uplinks.
The binding creates no additional guest PCI NIC. The native device owns its Ethernet identity and the guest owns network
policy. Uplink additions/removals require a stopped VM; stack reconciliation
recycles an active VM when applying them. Retargeting an existing binding follows
the existing stack network reconciliation constraints.

`pci_address` selects the endpoint address visible inside the guest. It is an
optional lowercase string in `0000:bb:ss.f` form: domain zero, buses `00`–`ff`,
slots `00`–`1f`, and functions zero through seven. For example,
`pci_address: "0000:20:05.0"` selects slot five on bus 32. The machine chipset
owns some root-bus positions; requests for those positions fail with an owner
and address diagnostic. Function zero must exist before other functions of
the same slot can be enumerated. Power-only ports cannot select a PCI address.

The hardware planner collects the full inventory before placing any endpoint.
It reserves every explicit request, retained position, and package VF range
first. New automatic attachments take the first free downstream endpoint
position, starting at bus one. NICs, volumes, vsock, guest-agent controllers,
and native devices share this planner. There are no per-kind device-count
quotas; PCI bus/function space and the machine topology remain finite.

Unused bus numbers remain reserved without creating every empty root port in
the guest. Launches create the required ports and a spare pool for live NIC
additions. When that pool is occupied, a stack addition restarts the guest to
create more ports; stopped guests can continue adding devices within the
available PCI address space.

Before launch, the daemon persists the attachment identities, PCI positions,
and supporting root complexes and ports. Removing an attachment leaves all
surviving positions unchanged. Additions fill the first available positions,
including holes left by removals. Restarts and YAML ordering changes do not
renumber surviving devices. Device and volume membership changes restart the
existing guest without replacing its disk or PCI map. A request that conflicts
with a retained endpoint or its supporting topology fails; changing an existing
explicit address requires recreating the machine. Package VF ranges remain
reserved even when their VFs are currently disabled.

Remove the retired `max_nic_slots` field from existing stack files. Machines
without a saved PCI map receive one on their first launch with this version;
that launch can change addresses assigned by the legacy placement rules.
Already-running guests keep their current hardware until restarted.

Unknown fields,
declarations, and ports are rejected. Image port membership is checked after resolving its
package during stack build or up; configuration validation requires no registry
access. The optional maps default to empty. Changing `devices.<name>.image`
updates the existing device when the replacement has the same device descriptor
(including ports, PCI interfaces, and filesystem support). Device identity,
peer credentials, bindings, persistent device files, and VM disks are retained.
All attached running or frozen VMs stop before any replacement is committed,
then start in dependency order using the existing restart confirmation or
`stack up --force`. References resolving to the same package do not require a
restart. Stopped consumers use the replacement on their next start.

`stack build` verifies and caches replacements without applying them to existing
devices. Unchanged references stay pinned; pulling a moved tag does not update
an existing device. Changing the build directory or switching between `build`
and `image` uses the same compatible update flow. Binding membership changes
restart the existing machine; incompatible device descriptors still require
teardown and recreation. Existing 0.5 files
need no migration; device fields are not recognized by formats 0.1–0.4. Format 0.5 retains the other 0.4 rules.

A native device binding may add optional `lifecycle: [observe, ensure_on]`;
each grant is independent, omission grants neither, and unknown or duplicate
grants are invalid. `observe` permits observing the bound VM. `ensure_on`
permits starting it without restarting or unpausing an already powered-on VM.
The existing native attachment lifetime and PCI slot limits apply. See the
[controller guide](device-lifecycle-design.md) for the complete two-VM example
and activation/teardown behavior.

A device package may additionally declare ownership of its chip's power lifecycle
with `ControlPower()` and its serial console with `ControlConsole()`. These
independent capabilities are part of the installed device manifest; they do not
add lifecycle values to stack YAML. Existing packages without these declarations
retain their explicit grants. See the controller guide for details.

See [native-devices.md](native-devices.md) for the exact declaration, lifecycle,
Go API, cross-host pairing, and simple broadcast interrupt register map.
Three-port devices use the same fields and require one local catalog. Each
attachment has two authenticated peers; multiple attachments may belong to one
VM. Existing two-port stacks retain their pairing behavior without migration.

## Virtual machines

Each `vms` key is the stack-local VM name.

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `image` | string or 0.2–0.7 build mapping | yes | none | Image reference or inline image build. In 0.7, string references may name registry tags or manifest digests absent from the local catalog. |
| `arch` | string | no | `host` | Guest ISA selection. |
| `accelerator` | string | no | `auto` | QEMU accelerator policy: `auto`, `kvm`, or `tcg`. |
| `machine_type` | string | no | architecture-specific runtime default | QEMU machine selection and properties; changes preserve the VM and use the restart confirmation flow. |
| `cpu_model` | string | no | image or runtime default | Final QEMU CPU model expression override, such as `max` or `max,+feature`. |
| `smbios` | mapping | no | empty platform identity | SMBIOS system and baseboard identity override. |
| `disk` | mapping | no | `{}` | Legacy primary attachment alias; use `volumes.default` in new files. Cannot be combined with `volumes.default`. |
| `nic_model` | string | no | runtime platform default | QEMU NIC model and optional device properties. |
| `firmware` | string path or mapping (0.5–0.7) | no | runtime platform default | QEMU boot firmware file or OCI package. |
| `boot_order` | list of objects | no | existing disk policy | Device order from each entry's required `source` (`network` or `disk`); BMC selections take precedence. |
| `netboot` | mapping | no | firmware default | Network boot protocols the EDK2 firmware enables; see below. |
| `cpus` | integer | no | image or runtime defaults | Restart-mutable positive virtual CPU override; zero means unset. |
| `memory_mib` | integer | no | image or runtime defaults | Restart-mutable positive memory override in MiB; zero means unset. |
| `hugetlb_backed` | boolean | no | `false` | Preallocate guest RAM from the host default-size HugeTLB pool; changes restart the VM while preserving its identity and disk. |
| `memory_merge` | boolean | no | `true` | Whether host KSM may merge this guest's memory pages. `false` starts QEMU with `mem-merge=off`; omitted and `true` keep QEMU's default. Cannot be combined with a `mem-merge` property in `machine_type`; changes restart the VM while preserving its identity and disk. |
| `tpm` | mapping | no | no TPM | When present, attach a persistent TPM 2.0 emulated by swtpm, with endorsement-key and platform certificates signed by the state directory's TPM manufacturer CA; changes restart the VM while preserving its identity, disk, and TPM state. Requires `swtpm` and `swtpm-tools` on the host. The mapping has no keys yet, so write `tpm: {}`; booleans and unknown keys are rejected. |
| `nics` | ordered list of NICs | no | one NIC on `default` when omitted or null | List order determines initial allocation; retained attachments keep their saved PCI positions after reordering. In 0.6 and 0.7, an explicit empty list disables ordinary managed NICs. |
| `volumes` | mapping of binding names to attachments; legacy ordered list also accepted | no; named attachments require 0.4–0.7 | implicit primary attachment | `default` configures the primary disk controller. Other bindings attach persistent raw volumes declared at the top level. |
| `devices` | mapping of local binding name to device attachment | no; 0.5 through 0.7 only | empty | Each attachment requires `source` (a top-level device) and `port` (a declared device port); optional `pci_address` selects a guest endpoint address, optional `network` binds a declared managed network to a supported uplink, and optional `lifecycle` lists independent `observe` / `ensure_on` grants. |
| `allow_egress` | boolean | no | `false` | Permit host-mediated VM egress. Required when `publish` is non-empty. |
| `publish` | list of publications | no | empty | Host TCP ports forwarded to guest TCP ports. |
| `env` | mapping of name to environment value | no | empty | First-boot guest environment values. |
| `wait_ready` | boolean | no | `false` | Block `stack up` on the effective readiness probe. |
| `ready_timeout` | Go duration string | no | `30m` when `wait_ready` is true | Overall readiness deadline. |
| `probes` | probe override mapping | no | image probe registration | VM-specific readiness and health overrides. |
| `depends_on` | list of VM names | no | empty | Explicit startup dependencies. |
| `power_target` | VM name | no | empty | VM this BMC is authorized to power-control. |

`arch` accepts `host`, `x86_64`, and `aarch64`. The aliases `x86`, `amd64`,
`aarch`, and `arm64` normalize to their canonical values. Relative `firmware`
paths become absolute during normalization. `cpu_model` is passed to QEMU as
one `-cpu` expression and has higher precedence than both the inherited image
default and vm's platform default.

In formats `0.5`, `0.6`, and `0.7`, `vms.<name>.firmware` may instead be a mapping with exactly
one required string field, `image`, containing an OCI tag or digest reference.
Packages are selected for the guest architecture and pinned by digest when the
VM is created. Changing the reference requires VM recreation. See
[firmware packages](firmware-packages.md) for the package format and commands.
Older formats accept only the existing path string.

`accelerator` is available in every accepted stack format without a format
version bump. Omitting it is equivalent to `auto`, which prefers KVM for a
native-architecture guest and falls back to TCG when KVM is unavailable. `kvm`
requires usable KVM and never falls back; `tcg` forces software emulation.
Changing the value for a running or frozen VM requires the normal stack guest
restart confirmation. New and stopped VMs use the configured policy on start.

CPU and memory values cannot be negative. Their effective values after image
defaults and stack overrides must be positive. Effective machine properties
are resolved through the [canonical machine specification](machine-specification.md)
and reconciled as described in the [lifecycle guide](yaml-stacks.md).
Changing either effective value updates the existing machine rather than
recreating it. A stopped machine saves the new values before starting. A
running or frozen machine requires the stack guest-restart confirmation and is
restarted once after both values are saved; its identity, disk, and other
configuration are retained. This is restart reconciliation, not live CPU or
memory hotplug.

The primary disk is implicit from `image`. Its attachment can be configured as:

```yaml
vms:
  node:
    image: lab/node
    volumes:
      default:
        controller: nvme
```

Omitting `volumes.default`, using `default: {}`, or selecting `virtio-blk-pci`
retains the default primary controller. NVMe boot requires compatible guest
firmware and an operating system with NVMe support. Named volumes select their
controllers independently in `vms.<name>.volumes.<binding>`; config drives retain
virtio. The former preview field `disk_model` is rejected; replace it with
`volumes: {default: {controller: nvme}}` for a preview stack that used NVMe.

## SMBIOS

When `smbios` is present, at least one field must be non-empty.

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `manufacturer` | string | no | empty | System and baseboard manufacturer. |
| `product` | string | no | empty | System and baseboard product name. |
| `serial` | string | no | empty | System and baseboard serial number. |

Commas and newlines are invalid because these values are encoded into QEMU
SMBIOS arguments.

## Default boot order

`boot_order` is an optional per-machine list of objects. Each entry requires a
`source` string, and `network` and `disk` must each appear exactly once. No other
entry fields are currently supported. Put `{source: network}` first to persistently
try the provisioning NIC before local disk; put `{source: disk}` first to enable
network fallback after disk.
Omission preserves existing behavior, including image first-boot preferences.
Changing or removing the field with `vm stack up` saves the default for the next
VM launch without recreating, stopping, or restarting a running or frozen guest.
The current QEMU process retains its existing boot indexes, including on guest
resets; the new default takes effect when the VM is next launched. An already
accepted boot keeps its captured default. Existing registrations migrate with
no explicit default and retain their previous policy.

BMC one-time and persistent boot selections override this default. After a
one-time selection is consumed, later launches use the configured order again.
The runtime also restores this order for subsequent guest resets. A persistent
BMC selection continues to take precedence until cleared or replaced. Accepted
boots snapshot the default alongside their override, so later BMC changes do
not alter an in-progress boot or its recovery.

This field selects device priority, not PXE versus HTTP, and does not cause a
retry when a network boot fails. Firmware controls fallback to the next device;
a provisioning controller must request another reset when appropriate. Network
selects vmctl's existing provisioning NIC: the first attached managed NIC,
then host egress, then a modeled network device with an option ROM.

For a format 0.x deployment:

```yaml
vms:
  host:
    image: demo/host
    firmware: /usr/share/qemu-efi-aarch64/QEMU_EFI.fd
    boot_order:
      - source: network
      - source: disk
    netboot:
      protocols: [http]
```

Format 1.0 uses the same `boot_order` field under `machines.<name>`.
HTTP-only protocol selection still requires compatible EDK2 firmware.

## Netboot

`netboot` selects which network boot protocols the VM's EDK2 (OVMF or AAVMF)
firmware enables. Omitting it keeps the firmware default.

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `protocols` | list of strings | yes | none | Enabled protocols: `pxe` and `http`. |

`protocols` is a set, not a boot order. EDK2 creates the PXE and HTTP boot
options on the same NIC and orders them itself, so vmctl cannot put one before
the other. Each value may appear once.

- `[pxe, http]` (either order) is the firmware default and is stored as unset.
- `[http]` disables EDK2's IPv4 and IPv6 PXE through the
  `opt/org.tianocore/IPv4PXESupport` and `IPv6PXESupport` `fw_cfg` settings, so
  UEFI network boot uses HTTP only. It requires `firmware`, and the firmware
  must be built with UEFI HTTP boot.
- `[pxe]` is rejected: EDK2 has runtime settings for its PXE support but none
  that disables UEFI HTTP boot.

Changing `netboot` recreates the VM.

## NICs

NIC list order determines initial allocation. Retained NICs keep their saved
guest PCI positions after list reordering. A VM cannot attach the same network
more than once.

In formats 0.6 and 0.7, `nics: []` requests zero ordinary managed NICs. Omission and
`nics: null` retain the default attachment. Formats 0.1 through 0.5 retain
their existing behavior: omission, null, and an empty list all select one NIC
on `default`. Nonempty lists behave identically in every format.

```yaml
version: "0.6"
vms:
  isolated:
    image: lab/blank-arm64
    nics: []
    allow_egress: false
```

Native device attachments are independent of `nics`; an emulated native PCI
NIC can remain attached. `allow_egress: true` still adds its separate egress
NIC, so leave it false when no ordinary NIC is wanted. For guests with zero
ordinary NICs and no egress, the runtime disables QEMU's implicit networking.
Normalized configuration preserves `nics: []` across save and reload.

Changing an existing VM to an empty list follows the existing NIC-removal
workflow, including restart confirmation for a running guest. Existing
stacks do not migrate automatically: opt in by choosing format 0.6 and
explicitly setting an empty list. Older clients reject version 0.6 before
changing runtime state.

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `network` | string | yes | none | Local network key or direct managed-network name. |
| `ip` | CIDR prefix string | no | empty | Declarative guest address used by supported networking and readiness flows. |
| `mac` | unicast MAC string | no | stable derived address | Explicit guest MAC address. |

IP prefixes and MAC addresses are canonicalized. Explicit multicast MACs and
duplicate explicit MACs on one VM are invalid. Omitted MACs are derived from
machine and network identities and remain stable across restarts.

Membership-only reconciliation preserves retained NIC slots, PCI positions,
and values. New NICs use the first free slots and can be hot-attached when
supported, regardless of their YAML order. Removal requires a guest recycle.
Reordering retained NICs leaves their positions unchanged; changing a retained
NIC's IP or MAC is immutable drift.

## Port publications

Publications require `allow_egress: true`. Host endpoints must be unique across
the entire stack.

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `host_port` | integer | yes | none | Host TCP port, from 1 through 65535. |
| `guest_port` | integer | yes | none | Guest TCP port, from 1 through 65535. |
| `protocol` | string | no | `tcp` | Transport protocol. Only `tcp` is accepted. |

Normalized publications are sorted by protocol and then host port.

## Guest environment

Environment names must be valid shell variable names. A value is exactly one
of a literal string or a host-process environment reference.

```yaml
env:
  MODE:
    value: test
  TOKEN:
    valueFrom:
      env: VM_TEST_TOKEN
```

| Field | Type | Required | Default | Meaning |
| --- | --- | --- | --- | --- |
| `value` | string | exactly one value form | none | Literal guest value. |
| `valueFrom.env` | string | exactly one value form | none | Host environment variable resolved by `stack up`. |

At most 256 entries and 64 KiB of encoded data are accepted. Names and values
cannot contain NUL; values also cannot contain carriage returns. Newlines in
values are supported and preserved. Existing single-line values are unchanged.
Resolved values are plaintext immutable machine configuration, not a secret
store. The complete delivery and security contract is in
[Guest environment](guest-environment.md).

## Probes

`probes` is itself a strict, versioned mapping. Its `version` defaults to `1`
when omitted and, when present, must equal `1`. At least one of `readiness` or
`health` must be present. Either slot is a provider mapping or the scalar
`disabled`.

Provider mappings accept the fields `provider`, `timeout`, `interval`,
`attempts`, `reboots`, `user`, `command`, `transport`, `port`, `path`, `method`,
`success_statuses`, `success_marker`, and `failure_marker`. Field compatibility,
defaults, limits, and effective image/stack precedence are defined by the
[readiness and health specification](health-probes.md).

`wait_ready: true` conflicts with an explicitly disabled readiness probe. If no
effective readiness probe exists, `stack up` cannot satisfy a readiness wait.

## Dependencies and power control

Every `depends_on` entry and `power_target` must name a VM in the same file. A
VM cannot depend on or target itself, and the combined dependency graph must be
acyclic. Duplicate dependencies have no additional effect.

`power_target` creates an implicit startup dependency and an authorization
binding from the BMC VM to its target. Only one VM may control a particular
target. Ready VMs start in topological order, with alphabetical ordering among
peers whose dependencies are satisfied.

## Reconciliation and ownership

An unchanged plain `stack up` is idempotent. It does not rebuild existing
images or replace existing disks. `stack up --build` is an explicit request to
rebuild declared images. Conflicting ownership or immutable drift fails
instead of silently replacing resources. Effective `cpus` and `memory_mib`
changes are restart-mutable and preserve the existing machine and disk.

Omitting a previously owned resource from a later file does not prune it.
`stack down` removes declared owned machines and networks, reports omitted
owned resources as orphans, and retains volumes, external resources, and
images. `stack down --remove-orphans` also removes omitted owned machines and
networks. `stack down --volumes` additionally removes stack-owned volumes.

An accepted `stack up` records the absolute manifest path, its content digest,
and VM dependency order in the selected state directory without changing the
YAML schema. `stack list` and `stack inspect <name>` expose that registration.
`stack down <name>` and its equivalent `stack rm <name>` destroy the complete
owned resource set without reopening the manifest, so teardown still works
after the file moves or is deleted.

This ownership behavior is shared by formats 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, and 0.7 because the meaning of a stack
file includes both its desired resources and the deliberate absence of
implicit pruning.

## Compatibility

Format 0.1 names the strict grammar implemented before and after stack files
gained a self-declared version. An omitted marker is legacy 0.1. Format 0.2
moves build ownership from the top-level `images` map to the consuming VM's
`image`, adds build arguments, and makes builds during `stack up` explicit.
Format 0.3 retains the 0.2 image grammar and adds the optional owned-network
`link.interface` mapping. Format 0.4 retains that grammar and adds top-level
named volumes plus ordered VM volume attachments. It does not reinterpret or
automatically upgrade 0.1, 0.2, or 0.3 files.
Format 0.6 retains format 0.5 and gives an explicit empty `nics` list its
zero-NIC meaning; omitted and null lists retain the default. No earlier format
is reinterpreted or automatically migrated.
Format 0.7 retains the 0.6 resource shape and opts into the image reference,
source-validation, and acquisition rules above. Existing files need no migration;
change the quoted version to opt in after choosing explicit registry references
for publishable images. Clients without 0.7 support reject it before mutation.
Normalized output always carries the effective marker so generated files are
self-describing. Within each accepted format:

- normalization may make defaults and canonical forms explicit;
- unknown fields remain errors rather than forward-compatible extensions;
- a field's type, default, validation, or meaning is part of the format; and
- incompatible changes require a new format version and a documented migration
  policy.

Unsupported versions fail before the command opens managed state or performs
external effects. A later release may require the marker after a separately
documented deprecation period; 1.0 continues to accept existing unversioned
files.

The project-wide duration of compatibility guarantees remains part of the
[release and compatibility plan](../TODO/release-and-compatibility.md).
