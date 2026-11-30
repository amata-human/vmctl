<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Operational reliability papercuts

Status: in progress

Priority: HIGH

## Purpose

This plan records operational failures observed while exercising real lab
workflows. Work proceeds in the order below: all P0 items before P1, and all P1
items before P2. Within a priority, the listed order is the current execution
order.

The suggested fixes are starting directions, not accepted interface or storage
contracts. Each item must be specified against the existing compatibility,
error-handling, runtime, and ownership contracts before implementation.

## Ordered queue

### 1. P0: reliable guest copy

Implementation status: the Docker-shaped `vm cp SRC DST` command now provides
recursive local-to-guest and guest-to-local transfer over the private vsock SSH
path. Relative local paths,
root-relative guest paths, explicit colon-bearing local paths, running-machine
validation, and unsupported stream or cross-machine forms are defined and
covered by regression tests. Recovery tests exercise fail-before, fail-after,
cancellation, and clean retry in both directions, plus a scripted interrupted
partial transfer. The Docker `-a`, `-L`, `-q`, and `-` forms,
end-to-end checksum reporting, atomic replacement, and dedicated progress
output remain to be specified and implemented.

Observed impact: `vm shell` dropped stdin streams, did not consistently forward
`/dev/stdin`, consumed enclosing heredocs, and sometimes hung. `vm publish`
could not substitute for copying because isolated VMs have no egress NIC.

Suggested direction: harden the initial `vm cp` transport with checksums,
atomic rename, full Docker-compatible ownership and symlink options, and
dedicated progress reporting while retaining the no-egress transport.

### 2. P0: durable and manageable operations

Observed impact: detached `vm stack up`, `vm restart`, `vm shell`, and
`vm logs --follow` processes repeatedly survived their wrappers. A stuck
graceful restart blocked a later force-stop behind the same daemon request
path.

Suggested direction: introduce durable operation IDs with
`vm operation list`, `vm operation show`, and `vm operation cancel --force`.
Force operations must preempt graceful waits, and client cancellation must
propagate predictably.

### 3. P0: useful failure diagnostics

Observed impact: `vm image build` reported only `Packer backend exited 1`; the
transient builder and its pod logs were deleted. Earlier preflight failures
exited nonzero without a diagnostic.

Suggested direction: always preserve a bounded failure bundle and print its
path. Add `--retain-on-failure`, phase names, the failing command, nested
stderr, and guest diagnostics. Coordinate this with the redacted diagnostic
[bundle plan](diagnostic-bundles.md) and the existing
[subprocess-debug artifact contract](../docs/subcommand-debug-logs.md). The
source report also cited `PLAN.md:785`; no `PLAN.md` is present in this
checkout, so that reference must be resolved when this item is specified.

### 4. P0: protect referenced image layers and repair broken machines

Observed impact: restarting a retained control plane failed because a backing
artifact had disappeared. Rebuilding produced a new hash instead of restoring
the referenced object, leaving the stopped machine unstartable.

Suggested direction: prevent garbage collection or removal of layers
referenced by machines, expose dependency integrity in `vm inspect`, and
provide a supported repair or rebase workflow.

### 5. P1: observable and configurable image verification

Observed impact: starting the retained VM hashed a 54 GB sparse parent and
failed after roughly 30 seconds. The timeout override was available only
through `.vm.cfg`, and `--state-dir` changed where that configuration was
discovered.

Suggested direction: show verification progress, use sparse or content
metadata, add a CLI timeout flag, and provide `vm config show --effective`
with value provenance.

### 6. P1: predictable path and configuration resolution

Observed impact: relative image-build and stack paths were resolved against
daemon or remote context rather than the invoking shell. Non-login SSH also
had no `vm` in `PATH`.

Suggested direction: canonicalize client-side paths before RPC and show the
resolved path, state directory, and configuration sources in verbose output.

### 7. P1: target-scoped stack recovery

Observed impact: one DPU needed additional RAM and recreation, but stack
ownership correctly blocked standalone mutation while full reconciliation
required unrelated stack shutdown. Dynamic-media drift also masked the
requested change.

Suggested direction: add `vm stack plan/apply --target MACHINE`, report all
drift, and identify which fields require recreation. This item does not by
itself approve a stack YAML schema change; any such change requires separate
schema approval.

### 8. P1: explainable cache semantics

Observed impact: sources outside the immediate build directory repeatedly
produced stale BMC, DPU, PXE, DOCA OVS, and shim contents. Mutable artifact
tags made freshness harder to prove.

Suggested direction: preserve Docker-like parent semantics while explaining
the parent digest, declared inputs, cache-hit reason, and content or version
assertions. Do not silently rebuild parents.

### 9. P2: forgiving command discovery and capability errors

Observed impact: plausible commands such as `vm console` and `vm list` failed
because the installed commands were `vm machine console` and `vm ps`. `vm run`
also could not express the ARM firmware required by a diagnostic image.

Suggested direction: add aliases or `did you mean` suggestions and clearly
report required firmware capabilities.

## Cross-cutting acceptance expectations

- Every bug fix includes a regression test that fails without the fix.
- New terminal diagnostics follow the structured diagnostic contract and are
  rendered exactly once.
- Long-running work remains observable and cancellable after client
  disconnects.
- Isolated-guest workflows do not depend on guest network egress.
- Existing machines, stacks, image references, and configuration retain a
  documented compatibility or repair path.
- Any stack YAML field or semantic change is presented separately for explicit
  approval before implementation.

## Immediate next step

Complete the first P0 item: specify checksum exchange, atomic replacement
behavior, Docker-compatible ownership and symlink options, dedicated progress
output, and cancellation semantics for the implemented guest-copy transport.
