<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Foreground stack serving

Status: proposed

Priority: HIGH

## Motivation

Container and service-manager deployments need one foreground command that
owns both the runtime daemon and one stack instance. Today `vm daemon` blocks
without applying a stack, while `vm stack up` requires an existing daemon and
returns after convergence. A container therefore needs an unshipped supervisor
to start the daemon, wait for its socket, apply the stack, forward signals, and
stop guests in the correct order.

`vm stack serve` should provide that bounded lifetime without binary hooks,
Kubernetes awareness, or raw operator commands.

## Scope

- Add one foreground `vm stack serve` command for one stack file and state
  directory.
- Start and own the same full command and BMC-power daemon used by `vm daemon`.
- Make the daemon socket available before internal stack convergence while
  retaining one top-level owner for startup and shutdown.
- Apply the equivalent of `stack up`, including format-0.3 network links when
  declared, and block only after successful convergence.
- Keep the daemon command socket available for ordinary same-UID inspection,
  health, shell, logs, and power operations while serving.
- Handle SIGINT and SIGTERM by stopping stack machines, cleaning serve-owned
  runtime link effects as specified by their owner, stopping the daemon, and
  returning a deterministic exit status.
- Stop guests but retain stack state, images, disks, and definitions; serve
  termination is never `stack down`.
- Preserve full-daemon AF_VSOCK BMC control by default and provide an explicit
  command-only mode for environments where another daemon owns port 4051.
- Prevent two serve commands from claiming the same stack instance.
- Classify and render startup, daemon, signal, stop, and cleanup failures once.

## Non-goals

- Attaching the caller to one guest console or multiplexing several consoles.
- Restarting a guest whose QEMU process exits unexpectedly.
- Replacing independent per-machine runtime supervision or promising survival
  across pod, cgroup, logout, user-manager, or host termination.
- Running arbitrary before/after binaries, shell hooks, or Kubernetes lifecycle
  commands.
- Creating CNI interfaces, applying Kubernetes resources, or interpreting pod
  metadata.
- Serving several stack files from one foreground command.
- Deleting stack resources, state, disks, images, or external interfaces on
  signal.

## Proposed CLI and data model

The proposed command is:

```sh
vm --state-dir /var/lib/vm stack serve -f /etc/vm-lab/vm.yaml
vm --state-dir /var/lib/vm stack serve --command-only -f /etc/vm-lab/vm.yaml
```

`-f` retains the existing `vm.yaml` default. Candidate `--build` and `--force`
flags retain their `stack up` meanings if included; serve must not introduce a
second definition for image or reconciliation authorization.

`stack serve` is a process-local composite command even though other `stack`
subcommands remain daemon clients. CLI routing must special-case this exact
subcommand so it can create the daemon rather than trying to contact one. It
fails if the user's daemon runtime lock or the selected stack-serve claim is
already held.

No durable serve session is required. A kernel-released, owner-only claim keyed
by canonical state directory and stable stack identity prevents a second serve
process from owning the same lifecycle. Durable machine, network, export, link,
and stack state remain authoritative after a crash.

The lifecycle is:

1. Resolve and validate the stack file and state directory without mutation.
2. Acquire the daemon runtime lock and stack-serve claim.
3. Start the Unix command server and full AF_VSOCK power service, unless
   `--command-only` was requested.
4. Converge the stack through the same application services and ordering as
   `stack up`.
5. Block while the daemon remains healthy and the process context is active.
6. On signal, reject a second serve owner, stop this stack's machines in reverse
   dependency order, reconcile serve-owned network-link runtime, and then stop
   daemon listeners.
7. Release claims and exit zero only when requested shutdown and cleanup
   complete successfully.

An unexpected guest exit does not end serve in the initial delivery. Runtime
inspection exposes the stopped or failed guest, but automatic restart policy
belongs to independent runtime supervision.

## Implementation phases

1. Approve exact signal, startup-failure, command-only, concurrent-command,
   serve-claim, and cleanup semantics.
2. Refactor daemon startup so `vm daemon` and `stack serve` share one typed
   process-local service without spawning or shelling out to `vm`.
3. Add exact CLI routing and a stack-serve application coordinator with one
   cancellation and error boundary.
4. Implement daemon-ready, stack-up, foreground wait, reverse stack-stop, link
   cleanup, and listener-stop ordering with retained cleanup errors.
5. Add serve claims and deterministic conflicts for an existing daemon, second
   serve instance, stack down, and overlapping lifecycle mutation.
6. Add signal, failure-injection, real-subprocess, BMC-port, and container
   acceptance.
7. Document the foreground contract and update the Kubernetes deployment guide
   after the command and format-0.3 link integration are accepted.

## Verification strategy

- Exact CLI parsing and routing tests proving `stack serve` stays local while
  other stack commands remain daemon clients.
- Coordinator tests for daemon-start failure, stack validation failure, stack-up
  failure, context cancellation, stack-stop failure, link cleanup failure,
  listener failure, and claim-release failure.
- Signal tests using the repository-built binary as a subprocess, with bounded
  SIGINT and SIGTERM shutdown and exact exit status.
- Tests proving no machine starts before all format-0.3 links converge.
- Same-UID socket tests proving inspection and BMC operations remain available
  while the foreground command blocks.
- Conflict tests for an existing daemon, second serve process, same stack under
  another source path, and unrelated state directories.
- Crash/restart tests proving the next serve reconciles durable state without
  duplicate QEMU, export, bridge, or link runtime.
- Full-versus-command-only acceptance around AF_VSOCK port 4051.
- Container acceptance proving PID 1 receives SIGTERM, guests stop within the
  grace period, state persists, and a replacement container restores the stack.
- Normal tests, recovery tests, race tests, vet, build, and license validation.

## Acceptance criteria

- One `vm stack serve` invocation starts the daemon, converges one stack, and
  remains in the foreground without an external supervisor script.
- The command does not report ready or enter its foreground wait until every
  required network link and machine startup operation succeeds.
- SIGINT and SIGTERM stop stack machines before the daemon exits and never run
  stack down implicitly.
- The full mode preserves guest BMC power behavior; command-only mode omits only
  that listener and is explicit in help and diagnostics.
- Another process cannot serve the same stack or replace its daemon socket.
- An abrupt process or container failure leaves recoverable durable intent and
  the next serve does not duplicate runtime objects.
- No arbitrary hook, Kubernetes API, shell interpreter, or raw CNI behavior is
  added to the core command.

## Risks

- Combining server and client lifecycles can deadlock shutdown if stack stop
  depends on a listener that has already been cancelled.
- A long-running serve worker can be mistaken for per-guest supervision even
  though it does not restart crashed QEMU processes.
- Full-daemon AF_VSOCK ownership conflicts with any host or container daemon on
  the same kernel.
- Capability-bearing link reconciliation can broaden daemon worker privileges
  unless capability use is isolated.
- Kubernetes may send SIGKILL after its grace period, interrupting reverse
  cleanup and leaving only crash reconciliation available.
- Stack identity based only on a mutable name or source path can allow two serve
  owners to describe the same durable resources.

## Unresolved decisions

- Whether `--build` and `--force` are accepted on serve in the first delivery.
- Whether `--command-only` belongs on `stack serve` or uses a more general
  daemon-mode option.
- The exact stack-serve claim identity and which concurrent stack commands are
  allowed while it is held.
- Whether initial stack-up failure performs best-effort stack stop before
  returning or remains alive but unready for inspection.
- Whether clean serve termination removes link runtime while preserving desired
  intent or leaves it until the pod network namespace disappears.
- How readiness is exposed to a service manager or Kubernetes probe without
  making Kubernetes part of the command contract.

