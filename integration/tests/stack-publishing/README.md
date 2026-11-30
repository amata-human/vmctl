<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Stack image publishing acceptance

This standalone workflow verifies the format 0.7 producer/consumer contract.
It is separate from the existing L0 case registry.

Run it inside the disposable development VM prepared by the repository's
`deploy-vmctl-vm` skill. Use the checkout under test for `vm` and put
`vm-integration-registry` in `PATH` during test setup. The registry helper is
built from `integration/tests/registry-transfer/cmd/registry`; the regular
`just build` compiles its executable as `registry`, which test setup installs
in `PATH` under the name `vm-integration-registry`. The script invokes
both commands by name. It also requires Python 3, curl, the normal image-build
dependencies, and readable/writable nested KVM; it never falls back to TCG.

Provide a prepared Ubuntu library parent in the caller's daemon catalog:

```sh
VM_STACK_PUBLISHING_SOURCE_STATE_DIR=/absolute/path/to/source-state \
  bash integration/tests/stack-publishing/run.sh
```

The default parent is `library/ubuntu-26.04-amd64:latest` on amd64 and
`library/ubuntu-26.04-arm64:latest` on arm64. Set
`VM_STACK_PUBLISHING_PARENT` to select another compatible library parent,
preferably an immutable image hash. Alternatively, supply a previously exported
artifact with `VM_STACK_PUBLISHING_PARENT_ARTIFACT=/absolute/path/parent.vmi`;
the script imports it as `stack-publishing/parent` without contacting the
caller's daemon. The parent must provide the library's runtime SSH/vsock and
managed-key setup. ARM builds also stage the installed AAVMF firmware into the
test's build directory before image construction. ARM guests use
`firmware/QEMU_EFI.fd` beside the stack file; the workflow copies that runtime
asset to the consumer while omitting the image build sources.

Run the fixture checks without a VM:

```sh
python3 -m unittest discover -s integration/tests/stack-publishing -p 'test_*.py'
```

The workflow starts its own daemon, two isolated image catalogs, and an
authenticated registry listening only on an ephemeral loopback port. It then:

1. Builds an image shared by two VM definitions and publishes it with
   `stack push`, then builds its replacement from a tracked recipe change.
2. Copies the unchanged YAML to a consumer directory without its build sources.
   `config` and `validate` succeed; `up --pull never` fails before creating VMs.
3. Deploys both VMs with ordinary `up`, checks their readiness, KVM acceleration,
   and immutable image hashes, and verifies one registry manifest fetch.
4. Publishes the changed image, verifies both remote and local replacement
   require `--replace`, and retains the original local
   image version. Running guests keep their original image, runtime identity,
   and guest-written disk contents; `up` reports image drift until recreation.
5. Tears down and prunes the consumer, prefetches with `stack pull`, then stops
   the registry and deploys with `up --pull never`.
6. Repeats ordinary `up` offline and verifies machine IDs, writable disk paths,
   creation times, and runtime generations remain unchanged.

A failing Packer sentinel in the consumer daemon's `PATH` verifies deployment
does not invoke image construction. Both producer images are built before
installing that sentinel, while the registry keeps the first image until the
replacement phase. The producer recipe and its consumed assets
are staged under the test build directory, and builds use the normal cache.

An EXIT trap tears down both stacks and stops the test daemon and registry after
success or failure. Successful runs remove their temporary files; failed runs
retain logs and stopped state for diagnosis. Cleanup failures return nonzero
and identify retained state. The owning outer-VM workflow must always remove
the disposable outer VM as well.
