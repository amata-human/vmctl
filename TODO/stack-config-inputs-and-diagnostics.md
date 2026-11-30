<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Stack source diagnostics and portable paths

Status: in progress

Priority: HIGH

## Motivation

Stack parsing is strict and its environment preflight is already implemented,
but most semantic failures still identify only the stack and field value. An
operator may need several invocations to discover independent errors. Relative
paths are also replaced by absolute workstation paths during normalization,
which weakens portability and makes `vm stack config` output host-specific.

## Scope

- Retain YAML source spans for mapping keys and scalar values through semantic
  validation.
- Report independent schema, reference, and path failures together in stable
  source order while suppressing derivative errors.
- Preserve the portable spelling of path-bearing values separately from the
  canonical path used for filesystem operations.
- Validate build contexts and future bind sources for existence, symlink
  policy, expected file type, and allowed boundaries before mutation.
- Keep the accepted strict YAML, duplicate-key, alias, and unknown-field
  behavior.

## Non-goals

- Docker Compose interpolation, include/import support, or shell expressions.
- Changing the accepted literal and `valueFrom.env` guest-environment model.
- Persisting YAML nodes or source locations in machine, image, or network
  state.
- Treating validation as a durable filesystem lock; callers must still handle
  races between preflight and use.

## Proposed CLI and data model

The command surface remains:

```sh
vm stack validate -f path/to/vm.yaml
vm stack config -f path/to/vm.yaml
vm stack build -f path/to/vm.yaml
vm stack up -f path/to/vm.yaml
```

Decoded values retain internal source metadata:

```go
type SourceSpan struct {
    File                  string
    StartLine, StartColumn int
    EndLine, EndColumn     int
}

type ResolvedPath struct {
    Source   string
    Absolute string
    Span     SourceSpan
}
```

Source metadata is diagnostic-only. `stack config` emits a cleaned path
relative to the declaring stack when possible; runtime operations use the
absolute value. Aggregated diagnostics render one summary followed by ordered
field-specific entries and preserve every underlying cause.

## Implementation phases

1. Retain source spans in a parsing representation without leaking YAML nodes
   into stack orchestration or durable state.
2. Define deterministic independence, suppression, grouping, and rendering
   rules for multiple diagnostics.
3. Introduce portable-plus-canonical path values and migrate build and firmware
   handling without changing runtime resolution.
4. Add pre-mutation path validation for build contexts and the path-bearing
   fields introduced by storage work.
5. Document the accepted source, aggregation, and portable-path contracts and
   remove this TODO.

## Verification strategy

- Golden diagnostics with exact file, line, column, field, and offending value.
- Multi-error tests proving independent failures aggregate in source order and
  derivative reference failures are suppressed.
- Relative, absolute, nested-stack, symlink, missing, wrong-type, and boundary
  escape path tests.
- Tests proving normalized output is portable while runtime clients receive
  canonical absolute paths.
- Regression tests ensuring diagnostics do not render unrelated environment or
  secret values.
- Normal tests, race tests, vet, stack validation, and build verification.

## Acceptance criteria

- Every semantic stack diagnostic identifies its declaring source span.
- Independent failures are returned together in deterministic order with all
  causes inspectable.
- Invalid paths fail before image builds or state/runtime mutation.
- `vm stack config` does not leak workstation-specific absolute paths for
  portable stack-relative inputs.
- Existing accepted stack schema, environment preflight, and runtime path
  behavior remain compatible.

## Risks

- A parallel source tree can drift from normalized configuration values.
- Over-aggregation can obscure the primary failure or repeat derivative noise.
- Symlink and filesystem state can change after validation.
- Portable rendering can become ambiguous when a canonical path is outside the
  stack directory.

## Unresolved decisions

- Whether portable output preserves exact original spelling or emits a cleaned
  stack-relative path.
- Which semantic errors are independent enough to aggregate.
- Whether source spans live beside typed values or in a path-indexed metadata
  table.
- How a future include/import feature would preserve a source stack.

