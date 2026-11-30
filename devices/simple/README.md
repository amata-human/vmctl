<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Simple broadcast interrupt device

This is the minimal device used by the core [integration tests](../../integration/tests/devices).
Its Go model runs inside QEMU through `pkg/device/native`. Core supplies peer
membership, messaging, authentication and reconnection. There is no payload
protocol or guest runtime component.

[`main.go`](main.go) demonstrates the ABI 2 setup lifecycle. It registers a
callback for `left` and `right`, creates a fresh model, declares the PCI identity,
binds a 4 KiB region to `Read`/`Write`, registers INTx and reset handlers, and
returns `Attach()`. Attach freezes registration and returns control to QEMU.

The package's interface is generated from those declarations when it is built.
From the checkout root:

```sh
vm devices build ./devices/simple --tag localhost/simple:dev
```

Stacks can instead declare `build: ./devices/simple`, which every
`vm stack build` and `vm stack up` rebuilds when the module has changed. The
device is its own Go module; its `go.mod` replaces vmctl with this checkout
for `go test`, while `vm` compiles it against its embedded SDK. Consumers of an OCI image need neither Go
nor this checkout. See [device interfaces](../../docs/device-interfaces.md) for the build
flow and runtime descriptor checks.

The guest sees experimental PCI ID `1234:11f0`, a 4 KiB BAR0, and a level INTx
interrupt. Its setup declares the same interface for `left` and
`right`; the model handles BAR0. Registers require aligned 64-bit little-endian accesses:

| Offset | Register | Write | Read |
| --- | --- | --- | --- |
| `0x00` | `SEND` | Any value attempts one notification to every authorized peer. | Number of peers that queued the last broadcast locally. |
| `0x08` | `RECEIVE` | Ignored. | Returns 1 if an interrupt is pending and clears it; otherwise 0. |

Notifications received before acknowledgement may coalesce. They carry no
payload, sender identity, delivery acknowledgement or exact event count to the
guest. A queued send is not a delivery guarantee; offline or full peers are
skipped independently. Unrecognized reads return zero and writes are ignored.
Reset clears local state; queued or in-flight notifications may reassert IRQ.

The model broadcasts to all peers supplied by core, regardless of role. It declares two exclusive ports, `left` and `right`. Multi-peer
broadcast is covered by the model's unit tests. The VM acceptance suite also
wraps this model in a three-port fixture with different PCI identities and BAR
layouts, with no change to stack YAML.
