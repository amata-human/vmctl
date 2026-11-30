<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Release process

Only the exact tagged revision is eligible for release. Core release gates are
formatting, host-safe unit, recovery, race, gosec, vet, Staticcheck, and build
checks, including the host-safe example contracts run by `just check-ci`.
VM example acceptance remains supplemental; it is separate from those required
host-safe checks.

The release describes `vm` as local-first lab infrastructure. It must preserve
the documented host-local ownership model and two-host network-pairing
contract without claiming a distributed scheduler, VM migration, or shared lab
state.

## Before tagging

- Confirm `CHANGELOG.md` has a complete entry for the intended final version
  with migrations, deprecations, security changes, and known limitations. A
  prerelease may retain that entry as `Unreleased`; before the final tag, date
  the entry and open a new `Unreleased` section above it.
- Confirm the [compatibility policy](docs/compatibility.md), supported host
  table, [security policy](SECURITY.md), README release status, and installation
  documentation are current.
- Run `just install-check-tools` once, then `just check-ci` and
  `just test-race` on the intended revision. This includes the MIT
  source-header check and the race-detector suite.
- Confirm every required GitHub check is green for that exact revision.
- Build the candidate archives and exercise installation, `vm version`,
  full dependency setup, `vm doctor`, daemon setup, image import, and a basic
  lifecycle in a clean supported Debian/Ubuntu amd64 environment. It may be a
  physical host or a VM that owns its kernel and systemd user manager and
  exposes the real AppArmor, KVM, vhost-vsock, namespace, and networking
  boundaries under test.
  The checked-in L1 compatibility matrix verifies ordinary source-revision
  dependency setup, repeated `vm setup` and `vm doctor`, daemon activation, and
  `vm network list`, but it does not replace this archive-installation and
  lifecycle qualification. Retain both forms of evidence for the exact
  candidate revision.
- Confirm the worktree contains no uncommitted release changes.
- Confirm the repository has immutable releases enabled and the security
  reporting route in `SECURITY.md` is available for the repository's current
  visibility. Enable private vulnerability reporting when GitHub offers it for
  that visibility.

## Reproduce artifacts locally

The builder accepts all source identity as explicit input and never derives it
from a mutable checkout:

```sh
revision=$(git rev-parse HEAD)
source_epoch=$(git show -s --format=%ct "$revision")
build_time=$(date -u -d "@$source_epoch" +%Y-%m-%dT%H:%M:%SZ)
just release-build 1.0.0 "$revision" "$build_time" "$source_epoch"
just release-check 1.0.0 "$revision"
```

The output is two deterministic Linux archives and `SHA256SUMS` in `dist/`.
Each archive contains only `vm`, `LICENSE`, and the
[archive installation README](packaging/release/README.md). Building the same
revision, version, timestamp, Go toolchain, and dependency graph produces the
same bytes.

## Publish

Push an annotated `v<version>` tag only after the checklist passes. The release
workflow repeats every core gate, derives build time from the tagged commit,
builds amd64 and arm64 archives, verifies them, creates a signed GitHub/Sigstore
provenance attestation from `SHA256SUMS`, and publishes the assets with generated
release notes. No long-lived signing key is stored in this repository.

Verify a downloaded archive with both mechanisms:

```sh
sha256sum --check SHA256SUMS
gh attestation verify vm-1.0.0-linux-amd64.tar.gz -R nvidia-dev/vmctl
```

## After publishing

- In a clean supported Debian/Ubuntu amd64 environment, confirm
  `vm version --format json`, `vm doctor`, daemon setup, image import, and a
  basic machine lifecycle. A physical host and a capability-faithful VM are
  equivalent for this check. Smoke-test the arm64 binary on a clean arm64
  environment when available; that manual/best-effort host tier does not gate
  1.0.
- Confirm the GitHub release, tag, changelog, archive names, checksum, binary
  metadata, and attestation all identify the same version and revision.
- For a final release, confirm the tagged changelog entry carries the release
  date and a new `Unreleased` section is already open for subsequent
  development.
- Retain the required workflow results and release attestation. Manual L0
  functional and main-push L1 compatibility manifests remain useful supplemental
  evidence, not a release requirement.
