<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Power/reset controller

The controller's initial policy ensures that an attached chip VM is powered on
after its host VM starts or undergoes a system reset. An already running or
paused chip is left alone. Startup also reconciles a host that is already
powered on. The chip can shut down and remain off until the next host start or
reset; this is not continuous desired-state enforcement.

The native `host` attachment starts a worker in `OnAttach` and cancels and joins
it in `OnClose`. It obtains `VMD.Chip(ctx, "chip")` and passes the policy callback
to `VMD.WatchHost`. The daemon owns lifecycle observation and the chip power
handle, even while the chip VM is off. The `chip` manifest port is declared with
`AttachChip()` and has no PCI function or native worker. See the
[device API](../../pkg/device/lifecycle.go).

Add a top-level source and a binding to each VM in a format 0.5 stack:

```yaml
devices:
  power:
    build: ./devices/power_reset_controller
vms:
  host:
    image: host-image
    devices:
      board_power: {source: power, port: host, lifecycle: [observe]}
  dpu:
    image: dpu-image
    devices:
      board_power: {source: power, port: chip, lifecycle: [ensure_on]}
```

The build path is relative to the stack file. Use `vm stack build` and
`vm stack up` with that file. The host binding consumes one native PCI slot;
the chip binding consumes none. The normal native build and package format is
used. The host's minimal PCI function reads zero from its BAR, ignores writes,
and raises no interrupts.

Stack stop/down revoke lifecycle authority. A host stop/start creates a fresh
native attachment and policy worker. Stopping only the chip through an ordinary
machine operation leaves the host policy running. After a terminal worker or
daemon connection failure, restart the host runtime; the failure is reported
once in its QEMU log. A partial stack stop also revokes the stack's sessions,
so restart the host attachment and run stack up afterward.

`model.Controller` receives the chip power handle. Its host-event callback calls
`EnsureOn(ctx)` and returns its result. VM identities, power state and operation
locking belong to the daemon.

Lifecycle events describe virtual machine hardware behavior. A new guest
kernel, including a kexec transition, does not itself trigger an action. Peer
reconnect, driver reload, PCI function reset, and pause/resume do not count as
host system resets. There is no automatic reconnect or event replay.

This initial policy does not model physical supply rails, PERST# timing,
BlueField firmware reset preparation, or chip readiness before host PCI
enumeration. Those remain distinct from starting a stopped chip VM.

Run the policy tests with:

```sh
go -C devices/power_reset_controller test -race ./model
```
