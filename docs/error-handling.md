<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Error handling

`vm` uses structured user-facing errors. A structured
error has a short summary, ordered labeled context, an optional hint, a stable
classification, and a wrapped cause. Its default `Error()` rendering includes
an actionable `hint:` when supplied. Otherwise it renders a non-sensitive
primary cause as labeled `system error:` context; `CauseSensitive` suppresses
that cause from human output. An empty hint is omitted.

```text
vm: stack file not found
  expected path: /work/vm.yaml
  hint: use '-f <path>' to select a stack file
```

Lower layers return errors without printing or logging them. OS and third-party
failures are classified at a semantic boundary and remain available through
`errors.Is` and `errors.As`; only the command boundary renders the user-facing
message. Rendered causes can include OS or tool details; sensitive values must
be excluded at their semantic boundary.

The stable classifications are `invalid_input`, `not_found`, `conflict`,
`permission_denied`, `unavailable`, `timeout`, `corrupt`, and `internal`.
Classifications are intended for Go error inspection; normal human output does
not print the code.

Structured diagnostics cover command and option validation, project and stack
configuration, resource lookup and ambiguity, lifecycle and ownership
conflicts, image builds and artifacts, machine disks and config drives, QEMU
and QMP, networking and exports, publications, shell and probes, and state
directory/SQLite failures. Resource ambiguity and dependency errors may carry
indented multi-line fields. Degraded operations retain a primary cause and
separate related cleanup or rollback causes; `errors.Is` and `errors.As`
traverse all of them.

Invocation errors exit with status 2. Operational failures exit with status 1.
The boundary separately classifies cancellation, deadlines, missing resources,
and permission failures. An unexpected error that has not reached a semantic
adapter renders its complete `Error()` message with the exact command name so
the original failure is not lost. Errors that can contain SQL, subprocess
output, host paths, credentials, or other sensitive values must therefore be
converted to a structured diagnostic at their semantic boundary. Mark a cause
that may contain sensitive data with `CauseSensitive`; wrapping it alone does
not suppress it. Wrapped causes remain available for programmatic inspection.

For errors with multiple causes, the first cause is the primary failure and
controls rendering and boundary classification. Later cleanup or rollback
causes remain available through `errors.Is` and `errors.As`, but cannot replace
the primary message or make a raw primary failure appear to be a timeout,
permission failure, missing resource, or another structured diagnostic.

Every CLI output writer is tracked. A command that cannot completely write its
normal output exits with status 1 and reports `command output could not be
written` on standard error when that stream remains available. Buffered table
output and framework-generated help/version output follow the same rule.

Raw managed-subcommand capture is available through the opt-in directory-valued
`VM_SUBCOMMAND_DEBUG_DIR` contract documented in
[`docs/subcommand-debug-logs.md`](subcommand-debug-logs.md). A durable artifact
path appears only after a failed eligible command was captured successfully;
capture failures remain secondary context.
