<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Releases and compatibility policy

Status: in progress

Priority: HIGH

## Motivation

The repository source reports `1.0.0-dev`, is licensed under MIT, defines
the intended 1.x compatibility lifetime, embeds deterministic build identity,
and can build checksummed amd64/arm64 archives with GitHub/Sigstore provenance
attestations.
The remaining release work is qualification of one exact prerelease revision
and confirmation of repository release/security settings. NICo and all other
examples exercise the tool but are not core release gates. Version 1 describes
`vm` as local-first lab infrastructure: lab is product vocabulary, while state,
stacks, placement, and pair lifecycle remain host-local interfaces.

## Scope

- Derive semantic version and source-revision information at build time.
- Publish checksummed, attested Linux binaries and reproducible release notes.
- Define compatibility promises for SQLite state, stack YAML, `.vm.cfg`, `.vmi`
  artifacts and network-pair tokens.
- Preserve the documented two-host, one-network-per-pair guest Ethernet
  contract without implying a global lab scheduler or distributed state.
- Publish a supported host matrix covering distributions, kernels, QEMU,
  Packer, architectures, KVM, AF_VSOCK, AppArmor, and network tooling.
- Define deprecation, migration, rollback, and security-fix policies.
- Add a changelog and a repeatable release checklist.

## Non-goals

- Promising compatibility for undocumented internal packages or SQLite tables.
- Supporting every Linux distribution or QEMU version.
- Building a hosted update service or package repository in the first release.
- Guaranteeing downgrade after a state migration without a verified backup.

## Current release gate

The checked-in version string is a development marker. The source defines the
intended 1.x contract, but it does not authorize a `v1.0.0` tag or imply that
the contract has been publicly released. The current gaps are explicit:

| Area | Current repository state | Required release decision or evidence |
| --- | --- | --- |
| License | `LICENSE` carries MIT and the NVIDIA notice; first-party source and documentation carry SPDX headers; `just check-license` is part of local and required GitHub CI; release archives include `LICENSE`. | No remaining license decision; preserve these checks in the exact candidate evidence. |
| Binary identity | `vm version` reports linked version, revision, build time, dirty state, and every supported persisted/wire format in text or JSON. | Confirm the tagged binary identifies the exact qualified revision. |
| Stack compatibility | Formats 0.1, 0.2, and 0.3 have explicit quoted markers; legacy unversioned files remain 0.1 throughout 1.x. | Preserve all three accepted formats for 1.x and enforce the documented deprecation policy for any later format. |
| State upgrade and rollback | SQLite migrations are automatic and an existing older schema receives a verified owner-only rollback point before migration; whole-directory disaster recovery remains operator-managed. | Exercise the documented same-directory rollback procedure in the exact upgrade candidate. |
| Runtime lifetime | Direct QEMU and network-anchor processes use strong identities, survive daemon restart and uninstall, and reconcile to stopped without automatic restart after user-manager teardown or host reboot. Nested-L1 run `direct-runtime-78fab40-20260826-02` accepted this contract at source revision `78fab40`. | Preserve the accepted lifetime contract in the exact final-candidate qualification; no runtime-lifetime design decision remains. |
| BMC replay | Shared machine exclusion is accepted; versionless multi-effect requests have no crash-safe replay guarantee. | Keep durable BMC replay outside the current product contract unless a future production use case justifies reopening the design. |
| Artifacts | Deterministic Linux amd64/arm64 archives include `vm`, `LICENSE`, and `README.md`; a verifier checks contents, modes, architecture, provenance, and `SHA256SUMS`; the tag workflow attests and publishes them. | Reproduce the candidate twice and verify its GitHub attestation after publication. |
| Repository controls | Immutable releases are enabled. Required CI and release workflows are checked in, and `SECURITY.md` documents the reporting fallback for repository visibility without private vulnerability reporting. | Enforce the documented **Build and unit tests** and **Host-safe and static checks** statuses on `main` before publishing a release candidate. |
| Qualification | Required host-safe CI runs formatting, unit, recovery, vet, and build gates before merge; the main-only race workflow and tag workflow retain race coverage after merge and on the exact release revision. L0 functional acceptance runs complex cases directly on assigned amd64 hosts, using KVM when available and QEMU TCG otherwise. L1 compatibility boots each OS only long enough to install the candidate, run `vm setup` and `vm doctor` twice, verify its user daemon, and send `vm network list`; Debian/Ubuntu exercise automatic dependency installation while Rocky retains its documented manual dependency boundary. L1 remains KVM-backed and does not nest functional work. | Run the final prerelease archive installation/upgrade smoke matrix on `linux-amd64-cpu16` and retain the exact candidate manifest; ordinary source-revision L0/L1 manifests remain supporting evidence. |
| Examples | NICo and every checked-in example build on the tool. | Exclude example components, external repositories, and example acceptance from the core 1.0 support and release gate. |

## Proposed CLI and data model

`vm version` reports deterministic build identity, and an explicit structured
form supports automation:

```sh
vm version
vm version --format json
```

Build metadata should include `Version`, `Revision`, `BuildTime`, and `Dirty`.
Structured output also reports supported persisted and wire-format versions.
No release metadata belongs in the mutable state database.

## Implementation phases

1. Completed: define stable core surfaces and explicitly exclude examples.
2. Completed: define 1.x stack, state, artifact, project-config, and pair-token
   compatibility plus forward-only migration and manual rollback limits.
3. Completed: inject deterministic metadata and test exact text/JSON output.
4. Completed: define supported, manual/best-effort, and unsupported host tiers.
5. Completed in source: add deterministic archives, checksums, GitHub/Sigstore
   attestations, changelog, security-setting checklist, and release procedure.
6. Cut a prerelease and exercise installation, upgrade, and core workflows in
   a clean supported physical or virtual environment with faithful kernel,
   service-manager, security-policy, and device boundaries, while recording
   backup and rollback limitations. The ordinary L1 compatibility workflow
   qualifies host preparation but does not replace archive installation and
   upgrade qualification.
7. Publish a final release only from the exact qualified revision with retained
   unit, recovery, race, vet, build, checksum, and attestation evidence. L0
   functional and L1 compatibility manifests remain supplemental evidence.

## Verification strategy

- Exact text and JSON version-output tests for development and release builds.
- Archive-content, checksum, attestation, executable-mode, and architecture tests.
- Upgrade fixtures from every supported released state schema.
- Clean-environment installation and accepted-flow runs for the supported
  matrix; a capability-faithful VM and physical host are equivalent evidence.
- Documentation review proving each public format has an owner and policy.
- A release-candidate audit proving the README version status, roadmap, tag,
  artifact metadata, release notes, and binary output all identify the same
  revision and support level.

## Acceptance criteria

- The repository has an explicit license and versioned release artifacts.
- `vm version` identifies the binary and its supported persisted formats.
- Users can determine whether a host and existing state are supported before
  mutation.
- Release notes identify migrations, deprecations, known limitations, and
  verification completed.
- A documented process can reproduce the release without editing source files.
- The source tree never presents an unreleased development version as a
  published compatibility guarantee.

## Risks

- An overly broad compatibility promise can freeze immature interfaces.
- Attestation-service or repository-setting availability can block publication.
- Environment matrices can imply confidence that acceptance coverage does not
  justify when a VM or container lacks a required real boundary.
- Semantic versioning does not by itself prevent behavioral incompatibility.

## Unresolved decisions

- Whether a future release also needs direct offline signatures in addition to
  the accepted GitHub/Sigstore provenance attestation.
- Whether packaging beyond release archives belongs in this repository.
- Which exact clean physical or virtual environment and upgrade fixture
  constitute the final 1.0 prerelease smoke matrix within the documented
  support tiers.
