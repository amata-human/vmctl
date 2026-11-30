<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Reusable library builds

Every publishable library image owns a directory named `build` beneath
`library/`. The standalone Go tool in `tools/builder/` discovers those
directories recursively. Each build directory must contain exactly one regular
file named `Image.pkr.hcl`; generated output, test fixtures, and other Packer
files are not build nodes unless they are deliberately placed beneath their own
literal `build/` directory. Symbolic links are rejected during discovery.

The Packer recipe declares build-graph metadata as literal local values:

```hcl
locals {
  vm_name        = "library/dhcp-amd64"
  vm_from        = "library/ubuntu-26.04-amd64:latest"
}
```

`local.vm_name` is required and contains the complete `library/` tag. A root
omits `local.vm_from`; every non-root names exactly one discovered parent.
`local.vm_input_paths` is optional and lists normalized paths beneath
`library/` for shared inputs outside the image's owning directory. Paths must
be literal strings; absolute paths, parent traversal, duplicates, symbolic
links, and non-regular files are rejected. An image that compiles a repository
tool may additionally declare `local.vm_repository_input_paths`. Those paths
are normalized relative to the repository root and follow the same safety
rules. `library/vmctl-dev-amd64` and `library/vmctl-dev-arm64` declare their repository
source inputs so changes to the `vm` command, internal and SDK packages, or Go
module inputs change the image fingerprint.
Library VM images therefore form a rooted forest: a node has zero or one
parent, while one parent may have any number of children. Multiple child image
artifacts are never merged.

Names use slash-separated lowercase path segments. Physical organization and
logical naming are independent, so `library/network/dhcp/build` can continue
to publish `library/dhcp-amd64`. Names must be unique. Their CI slugs replace `/`
after the `library/` prefix with `--`; the planner rejects names whose encoded
slugs would collide.

## Planning and dependency depth

The builder validates missing parents, self-parenting, duplicate names,
ambiguous recipes, slug collisions, and parent cycles before producing a plan.
For the single-parent graph, a node's layer is its parent-chain length:

```text
layer(root)  = 0
layer(child) = layer(parent) + 1
```

The checked-in CI contract supports a maximum layer number of 6, representing
the seven possible waves 0 through 6. Planning fails before image work begins
when any node would exceed that limit. The JSON plan always contains all seven
layer entries, including empty later layers, and sorts nodes by logical name so
identical source trees produce stable matrices.

## Image input hashes

Builds are only hermetic if you only reference files within your build directory.
Core hashes the selected build directory; planner metadata for other paths does
not extend that cache key. Stage every consumed source, script, configuration,
and imported artifact inside `build/` before invoking `vm image build`. Compile
image-owned binaries inside the recipe after cache lookup. Explicit managed
parents remain dependencies and must be built or pulled first.

Core and the standalone planner share the canonical `internal/buildinput`
hashing implementation. For each image the planner records the content
digest, library-relative path, and permission mode of every regular file in the
directory that owns `build/`. It excludes `tests/` and generated `output/`
subtrees from that implicit input. Declared `local.vm_input_paths` and
`local.vm_repository_input_paths` are included in full, and a child includes
its parent's composite input hash. Repository inputs are reported as
`repository-file` rows so their paths cannot collide with library-relative
inputs. Because planning is intentionally offline, its dependency fingerprint
uses the parent's planner input hash. During an actual `vm image build`, core
instead records the resolved parent's immutable output image hash; that is the
cache key used to decide whether Packer can be skipped.

Planner fingerprints follow the declared graph: an image-owned change affects
that node and its descendants, and a declared shared-input change affects its
consumers. Owner-directory documentation is included; `tests/` and `output/`
are excluded. These planning fingerprints do not select registry tags or
replace core's build-directory cache key. Artifact-affecting
changes to shared builder semantics require an intentional bump of the
`vm.image.build-input/v1` schema in `internal/buildinput`.

Print a stable tab-separated input report or only the composite hash:

```sh
build/bin/library-builder --library-dir library inputs library/dhcp-amd64
build/bin/library-builder --library-dir library node library/dhcp-amd64 input-hash
```

The report contains one `file` or `parent` row per input followed by an `image`
row containing the composite hash. CI writes this report to the job log before
asking the planner to resolve the corresponding remote artifact.

Build and inspect the plan from the repository root:

```sh
just build
build/bin/library-builder --library-dir library --max-layer 6 plan
build/bin/library-builder --library-dir library matrix 1
```

The tool can build exactly one planned node through `vm` from `PATH`, without
passing explicit configuration or state options:

```sh
build/bin/library-builder --library-dir library \
  build library/dhcp-amd64
```

It runs an optional image-owned `build-inputs.sh` adjacent to `build/`, then
invokes `vm image build`. BMC and DPU hooks stage source files and pinned build
inputs; their image recipes compile the guest programs only after an image
cache miss. They do not require a host compiler. The command does not recursively
build or pull the parent. A caller must make the declared parent available
first, locally or through the manual registry publication flow.

## Manual registry publication

Automated matrix publication is disabled. The checked-in GitHub workflow has
only a manual dispatch trigger and accepts exactly one catalog image. It
publishes that image to `<repository>/library-<slug>:latest`; nested logical
names encode `/` as `--` in the flat NVCR repository name.

The selected image's parent must already be available as `latest`. Build and
publish dependencies in parent-first order; the workflow does not recursively
build them. Every library build requires usable KVM, and the workflow rejects
a TCG-only GitHub builder before starting the build. Restoring push-,
schedule-, or matrix-triggered library publication requires KVM-capable
builder nodes.

The planner's layers and input hashes remain useful for local ordering,
diagnosis, and future automation, but they do not select current registry tags.

## Agent development image

`library/vmctl-dev-amd64` and `library/vmctl-dev-arm64` are direct children of
their matching Ubuntu roots. Their build-input hooks stage repository source
inside each image's `build/source/` directory. The recipe compiles the binary
inside the guest with Go 1.26.10 after image-cache lookup and installs it at
`/usr/local/bin/vm`. Each image has a
sparse 220 GiB disk, installs the complete runtime and image-build dependencies
plus Go, `just`, and `ripgrep`, applies production host setup for the `vm`
account with lingering enabled, and requires `vm doctor` to pass during
construction. Its focused acceptance test checks the baked binary against the
current checkout build and repeats `vm doctor` after boot with nested KVM and
vhost-vsock available.

This image is infrastructure for the repository's agent workflow. Code under
test is still rebuilt from the transferred checkout and invoked from
`build/bin/vm`; the installed binary only supplies a known-ready bootstrap
host.

## Network images

DHCP, NAT, and PXE live beneath `library/network/` as three independent VM
images. Each architecture variant is a direct child of its matching Ubuntu
root:

```text
library/ubuntu-26.04-amd64       library/ubuntu-26.04-arm64
├── library/dhcp-amd64          ├── library/dhcp-arm64
├── library/nat-amd64           ├── library/nat-arm64
├── library/pxe-amd64           ├── library/pxe-arm64
└── library/vmctl-dev-amd64     └── library/vmctl-dev-arm64
```

NAT uses subnet offset 1, PXE offset 2, and DHCP offset 3. Each image installs
its own first-boot hook plus the shared guest-environment dispatcher so runtime
configuration is reapplied after later boots.

The architecture-specific `library/tor-amd64` and `library/tor-arm64` images
under `library/network/tor/` each derive directly from their matching Ubuntu
root. They preinstall stock FRR and persistent kernel forwarding support but
contain no site ASN, peers, addresses, or tenant configuration. Examples derive
site-configured children from these library images rather than reinstalling
FRR in an example-only root derivation. Their shared installer/configuration
inputs are declared explicitly in each recipe; build parents manually first.

## Acceptance metadata

`library/catalog.yaml` remains a small companion index for focused acceptance
test ownership and the existing publication workflow. Image build directories
and parent edges in it mirror the checked-in recipes while that workflow is
being migrated to consume arbitrary planner layers. Runtime resources,
component ownership, and generated image composition are not catalog data.

Each catalog image names a focused test. Run those tests explicitly after the
required images are available. The separate `network-stack` test verifies DHCP,
DNS, NAT, HTTP/TFTP configuration, and lease delivery across the three standalone
network VMs. Manual publication does not run these tests.
