<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Readiness and health probes

`vm` separates QEMU runtime state from guest readiness and health. Readiness
is a startup gate selected by `--wait-ready`; health is an observation made by
an explicit `vm health` invocation. There is no background monitor.

## Registration and precedence

An image declares defaults through the reserved string-valued Packer local
`local.vm_probes`. The value is versioned JSON:

```json
{
  "version": 1,
  "readiness": {"provider": "ssh", "user": "vm"},
  "health": {
    "provider": "http",
    "transport": "vsock",
    "port": 8080,
    "path": "/healthz"
  }
}
```

Unknown versions, providers, fields, incompatible provider fields, invalid
ports, and invalid duration strings fail image registration. Images without
`local.vm_probes` have no implicit readiness or health probe.

`vm run` and `vm create` accept `--probes-file <path>`. The JSON or YAML file
may replace either complete slot or set it to `disabled`; fields are never
partially merged. An explicit override takes precedence over the image
default. The image defaults, override, and effective normalized registration
are copied into machine state so rebuilding an image tag cannot change an
existing machine.

Normalized defaults are a 3-second per-attempt timeout, 1-second interval, and
one attempt. Durations are strings such as `500ms` or `2s` in both metadata and
state.

## Providers

- `ssh` with no command accepts an SSH banner over AF_VSOCK port 22. With a
  command argument vector, it uses the managed key and requires exit status
  zero. There is no implicit shell. Readiness probes may set `reboots` to the
  number of SSH availability transitions required before success;
  network-boot images default to one when it is omitted.
- `guest-agent` exposes a machine-private QEMU Guest Agent socket, verifies
  `guest-exec` capabilities, executes the declared argument vector, and polls
  for exit. A host timeout stops waiting but does not claim to terminate the
  guest process.
- `http` performs `GET` or `HEAD` over AF_VSOCK. Redirects are not followed;
  success defaults to status 200 through 299. Network-IP transport, TLS,
  credentials, bodies, and secret storage are not supported.
- `cloud-init` is readiness-only. It reads exact success or failure markers
  from the current boot's durable serial-console log. QEMU removes the prior
  boot's log before launch, so old markers cannot satisfy current readiness.

QEMU creates a guest-agent socket only when an effective probe needs it. Its
bidirectional serial socket and current-boot serial log live in the validated
owner-only runtime directory; `vm machine console` uses the socket while
cloud-init readiness and `vm logs` use the log. HTTP and SSH use the machine's
stable AF_VSOCK CID.

## Commands and observations

`vm run --wait-ready` fails before cloning or launch if no readiness probe can
be resolved. `--ready-timeout` must be greater than zero and bounds the overall
gate beginning after machine creation and startup complete; the creation
deadline does not shorten this readiness window. An SSH probe on a
network-boot machine must observe a banner, transport loss, and a
subsequent banner before it reports the installed target ready.

```sh
vm health appliance
vm health --wait --timeout 2m appliance
vm health -q appliance
vm logs appliance
vm logs --follow appliance
vm stack ps --check -f vm.yaml
vm stack ps --check --quiet --timeout 30s -f vm.yaml
vm inspect appliance
```

`vm health` exits zero only when every named running machine reports healthy;
it exits one for unhealthy, unavailable, unknown/no-probe, stopped, frozen, or
unresolved targets. Quiet output is one tab-separated `name status` record per
resolved target. Human output adds a bounded diagnostic.

Commands that wait print `Waiting for vm NAME to be ready...` or `Waiting for
vm NAME to be healthy...` on standard error before blocking. Standard output
remains stable for IDs, tables, and quiet-mode records.

`vm logs <machine>` writes the serial-console bytes already recorded for the
current or most recent runtime. `--follow` (or `-f`) continues reading appended
bytes until the command context is canceled. The log is opened relative to the
validated owner-only QEMU runtime directory with `O_NOFOLLOW`; a runtime made
by a version that predates serial logging must be restarted once.

`vm machine console <machine>` attaches to live serial input and output for a
running machine. Interactive terminals get a centered, resizable emulated
terminal with a fixed machine-and-escape metadata bar. At the beginning of a
line, enter `~.` to disconnect, `~~` to send a literal tilde, or `~?` to show
the escape help. Use `vm logs` when the output of interest was emitted before
the console attached.

`vm stack ps --check` applies the same one-shot health rules to every machine
owned by the selected stack. It checks only running machines with registered
health probes, using at most eight concurrent checks and one overall deadline;
the output remains ordered by machine name. Running machines without a health
probe report `unknown`, and non-running machines report their runtime state.
Quiet output includes every owned machine so scripts receive a complete stack
snapshot. Plain `vm stack ps` performs no probe I/O.

The last readiness and health observations are diagnostic caches. Each is
timestamped, tied to a runtime boot identifier, bounded to 4096 bytes, cleared
on lifecycle transitions, and discarded when its boot identifier is stale.
`vm ps` shows cached health with its age and performs no guest probe I/O.
Selecting a disk column, or JSON output, performs only a fresh host-side
inspection of each machine's writable disk.
`vm inspect` emits the persisted image defaults, override, effective
registration, runtime transport paths, and current observations as JSON.
Health observations, including stack-wide checks, are informational only and
never trigger restart, recreation, or other reconciliation.

Stack VM entries accept the same registration under `probes`; a stack override
replaces an entire image readiness or health slot and is persisted with the
machine.

The historical probe-state upgrade migrated legacy registered images and
machines with an explicit saved SSH user to an explicit SSH readiness
registration. New image builds receive no such fallback.
