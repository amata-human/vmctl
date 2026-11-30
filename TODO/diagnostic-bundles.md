<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Redacted diagnostic bundles

Status: planned

Priority: MEDIUM

## Motivation

Complex lab failures cross SQLite state, QEMU, QMP, namespaces, bridges,
WireGuard, VXLAN, probes, and guest services. A single bounded support artifact
would make failures reproducible and reviewable without requiring users to
manually gather privileged state or disclose credentials.

## Scope

- Collect normalized configuration, versions, capabilities, resource state,
  probe observations, selected logs, and observed host networking.
- Support machine-, stack-, network-, and state-scoped collection.
- Redact secrets, environment values, private keys, tokens, and unsafe paths.
- Record collection failures without aborting unrelated collectors.
- Produce an owner-only, versioned, bounded archive and inspectable manifest.
- Permit explicit guest diagnostic commands declared by trusted images or
  presets, with conservative defaults and output limits.
- Work for both active and partially broken labs.

## Non-goals

- Uploading bundles automatically or operating a support service.
- Capturing arbitrary process environments, memory, disks, or network traffic.
- Treating redaction as proof that a bundle is safe to publish publicly.
- Running mutating repair actions while collecting diagnostics.
- Collecting unrestricted guest commands supplied by an untrusted stack.

## Proposed CLI and data model

```sh
vm diagnose --output vm-diagnostics.tar.zst
vm stack diagnose -f vm.yaml --output stack-diagnostics.tar.zst
vm diagnose inspect stack-diagnostics.tar.zst
```

The manifest records format version, source binary, collection scope, times,
collector status, truncation, redaction counts, and entry digests. Each entry
has a semantic type rather than exposing arbitrary host paths.

## Implementation phases

1. Define the threat model, collection inventory, limits, and archive format.
2. Add pure state, configuration, version, and host-capability collectors.
3. Add QMP, runtime-log, namespace, bridge, pair, and probe collectors.
4. Implement centralized redaction, canaries, truncation, and partial failure.
5. Add a constrained trusted guest-diagnostics declaration.
6. Exercise bounded bundle retention in selected L0 acceptance failure cases.

## Verification strategy

- Seed distinctive credentials, keys, paths, environment values, and raw causes
  and assert they do not occur anywhere in the archive.
- Collector timeout, permission, missing-process, corrupt-state, and cancellation
  tests with deterministic partial results.
- Archive traversal, symlink, oversized-entry, and corruption rejection.
- Live collection from healthy, stopped, frozen, crashed, and partially paired
  stacks.
- Human review of a bundle produced by each major acceptance scenario.

## Acceptance criteria

- One command produces a useful bounded artifact for a failed stack.
- Failure of one collector does not erase successful independent evidence.
- Known sensitive canaries never appear in manifest, filenames, or contents.
- Every entry has provenance, digest, truncation state, and collection status.
- Collection performs no lab mutation and never elevates privileges implicitly.

## Risks

- Novel guest or subprocess output can bypass incomplete redaction rules.
- Host topology and usernames may remain sensitive even after secret redaction.
- Privileged observations may tempt implicit elevation or broaden attack surface.
- Diagnostic declarations can become an unbounded remote-command facility.

## Unresolved decisions

- Archive and compression format.
- Whether privileged collectors are omitted, separately invoked with `sudo`, or
  supplied through a narrow helper.
- Which host paths and identifiers are hashed, normalized, or preserved.
- How trusted guest diagnostic declarations are authenticated and versioned.
- Default and maximum bundle sizes and retention periods.
