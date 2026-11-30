<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Roadmap

This directory contains agreed work that is not yet implemented and accepted.
Each linked plan remains the detailed source for scope, behavior, verification,
risks, and unresolved decisions. This index is the concise source for current
status, priority, dependencies, and the next decision.

Completed work does not remain in this index. Its lasting behavior and
verification requirements belong in the relevant contract under `docs/`.

Checkout builds report `1.0.0-dev`, and release preparation is still active.
Do not create a release tag until the release row's acceptance criteria are
satisfied; tagged builds replace the development marker with the exact release
version.
Roadmap priority is not a release gate: only the release plan identifies core
1.0 gates. NICo and every other example are consumers of the tool and never
block the core release.

Roadmap work follows the accepted [lab model](../docs/lab-model.md): a lab is
the operator-facing environment, while projects, stacks, state, and placement
remain host-local. A plan must explicitly justify any future distributed
control plane instead of treating the word “lab” as one already exists.

## Vocabulary

Statuses:

- `proposed`: the problem is recorded, but scope or key decisions are not yet
  approved for implementation;
- `planned`: scope is approved, but implementation has not started;
- `in progress`: implementation or acceptance work has started; and
- `blocked`: no meaningful progress can continue until the named decision,
  authorization, environment, or external dependency changes.

Priorities:

- `HIGH`: current or next work that closes an active project, removes a major
  risk, or unblocks several other plans;
- `MEDIUM`: valuable sequenced work with a known purpose but no immediate
  commitment; and
- `LOW`: opportunistic or strategic work that should not displace higher
  priorities without an explicit decision.

## Active roadmap

| Plan | Status | Priority | Dependencies or overlap | Next decision |
| --- | --- | --- | --- | --- |
| [Docker-aligned CLI command tree](docker-aligned-cli-command-tree.md) | in progress | HIGH | Releases and compatibility policy, foreground stack serving, mutation/recovery scenario paths | Agree on the remaining Compose-style stack commands and service selection. |
| [Focused acceptance case disposition](focused-acceptance-migrations.md) | planned | MEDIUM | L0 functional acceptance; L1 host compatibility; release qualification; disposable and multi-host runner capacity | Decide whether direct MicroK8s installation and genuine multi-host orchestration are available on assigned L0 runners. |
| [Redacted diagnostic bundles](diagnostic-bundles.md) | planned | MEDIUM | Runtime daemon and direct-process contract; L0 acceptance harness | Choose the archive format and privileged-collector boundary. |
| [Pinned NICo bmc-mock DPU firmware reporting](pinned-nico-bmc-mock-firmware.md) | in progress | HIGH | Published reusable BMC image; NICo-local example; existing vmd BMC power protocol | Complete focused tests and a clean NICo-local run, then decide whether to upstream the CLI extension or retain the pinned downstream patch. |
| [Mutation actions and recovery matrix](mutation-sdk-and-recovery-matrix.md) | in progress | MEDIUM | Operations and recovery; L0 acceptance harness | Register the remaining mutating CLI scenarios and define canonical dry-client oracles without expanding the production action API. |
| [Operational reliability papercuts](operational-papercuts.md) | in progress | HIGH | Runtime operations and cancellation; diagnostic bundles; image layering; stack recovery; path and configuration diagnostics; CLI command tree | Finish checksum, atomic-replacement, Docker-option, progress, and cancellation semantics for the initial `vm cp` implementation. |
| [Releases and compatibility policy](release-and-compatibility.md) | in progress | HIGH | Core compatibility policy; build provenance; release artifacts; required CI | Enforce both required CI statuses on `main` and qualify one exact prerelease revision on the assigned NVIDIA runner before deciding whether to cut `v1.0.0`. |
| [Shared stack network references](shared-network-reference-counting.md) | proposed | MEDIUM | Stack source identity; stack-serve claims | Approve the state-local stack-instance migration and explicit stale-reference release semantics. |
| [Stack source diagnostics and portable paths](stack-config-inputs-and-diagnostics.md) | in progress | HIGH | Canonical path and diagnostic contracts; persistent-storage path inputs | Define source-span retention and deterministic aggregate errors. |
| [Foreground stack serving](stack-serve.md) | proposed | HIGH | Stack format 0.3 links; managed network links; runtime-daemon and BMC-listener ownership | Approve signal, startup-failure, serve-claim, command-only, and cleanup semantics. |
| [Persistent storage and bind mounts](storage-and-bind-mounts.md) | planned | MEDIUM | Direct-process identity contract; block topology; `virtiofsd`; stack ownership | Decide whether block volumes and bind mounts become separate deliverables. |

## Maintenance

Update this index in the same logical change whenever a plan is added, removed,
renamed, reprioritized, changes status, gains or loses a dependency, or reaches
a new next decision. The plan and index must agree. When work is accepted,
move lasting behavior to `docs/`, record its verification in tests and the
relevant durable contract, remove the plan, and remove its index row.
