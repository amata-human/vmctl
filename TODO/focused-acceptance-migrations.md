<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Focused acceptance case disposition

Status: planned

Priority: MEDIUM

## Motivation

L0 functional acceptance now runs complex product behavior directly on amd64
hosts with KVM or TCG, while L1 compatibility is intentionally limited to host
setup, doctor, daemon activation, and one read-only command. Three older
definitions still encode launcher-owned L1 topologies and must not silently
restore L2 work to the compatibility matrix.

## Scope

- Split the durable runtime/recovery assertions in `release-install` from exact
  release-archive qualification and place each in its owning workflow.
- Decide whether `k8s-vm-runtime` may install MicroK8s on a dedicated disposable
  L0 runner, then adapt or retire its old topology.
- Run `network-pairing-multihost` only with genuinely independent hosts, or
  retire it in favor of the maintained independent-state L0 pairing case.
- Remove each legacy `l1-topology` marker when its disposition is complete.

## Non-goals

- Adding a third default acceptance suite.
- Running functional cases or guest image builds inside L1 compatibility.
- Treating independent state directories on one host as genuine multi-host
  qualification.
- Changing the stack YAML schema or broadening automatic host setup support.

## Proposed CLI and data model

No public CLI or persisted-data change is proposed. A migrated functional case
uses the existing interface:

```sh
just test-acceptance <key>
```

Exact release-archive qualification remains owned by the release process rather
than becoming an ordinary source-revision compatibility cell. No replacement
for the internal `l1-topology` marker should be introduced unless a case has a
real runner capability that cannot be expressed by the two existing suites.

## Implementation phases

1. Split `release-install` into L0 runtime/recovery assertions and explicit
   release-candidate archive qualification.
2. Decide and implement the disposable-host boundary for `k8s-vm-runtime`.
3. Obtain real multi-host runner orchestration for
   `network-pairing-multihost`, or remove the redundant definition.
4. Remove the last legacy topology markers and update integration documentation.

## Verification strategy

- `just check-acceptance` continues to validate every retained definition.
- Each migrated case passes directly on an L0 host using either available KVM
  acceleration or the product's TCG fallback, without Docker launcher or L1
  environment assumptions.
- Workflow checks reject functional payloads, image work, or test selection in
  the L1 compatibility harness.
- Release qualification retains exact archive checksum, provenance,
  installation, upgrade, and rollback evidence outside ordinary compatibility.

## Acceptance criteria

- Every retained complex case has an explicit L0 or release-workflow owner.
- No default or focused functional case runs inside an L1 compatibility VM.
- Kubernetes acceptance mutates only a runner explicitly assigned for that
  purpose.
- Multi-host claims use genuinely independent hosts.
- No `l1-topology` marker remains.

## Risks

- Runtime-recovery cases may contend for ports or host-global resources when
  moved to parallel L0 jobs.
- Installing MicroK8s on a shared or persistent runner can damage unrelated
  workloads and host networking.
- A same-host pairing approximation can overstate confidence in routing,
  firewall, and underlay behavior.
- Release qualification can lose provenance if source-revision and archive
  evidence are combined without an exact candidate identity.

## Unresolved decisions

- Which disposable runner label, if any, permits direct MicroK8s installation.
- Which orchestration system can allocate two or more independent L0 hosts to
  one acceptance run.
- Whether release runtime-recovery belongs in the default L0 matrix or remains
  a focused exact-candidate workflow.
