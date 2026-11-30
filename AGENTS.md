<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Repository guidance

## Local development

- Trust vmctl’s build cache by default. Do not use `--no-cache` unless the
  user explicitly requests a rebuild or there is concrete evidence that cache
  invalidation missed a changed input. A fresh deployment does not imply
  rebuilding unchanged images.
- Build local binaries with `just build`. The recipe writes executables to
  `build/bin/`. Never use checkout-built binaries for real VM operations on the
  development host. Agent-authored library and example workflows may use the
  installed `vm` from the host `PATH` as described under VM operations.
- Treat `build/bin/` as an agent-local testing detail. Do not reference it from
  CI workflows or CI-owned scripts. CI must install any repository commands it
  needs into its tool `PATH` during setup and invoke them by command name, such
  as `vm` or `vm-library`.
- Every bugfix must include a regression test that fails without the fix and
  passes with it.

## Library image build contexts

- Library images must be self-contained unless the user explicitly authorizes
  an exception. Keep every host-side file consumed by an image recipe inside
  that image's `build/` directory, including scripts, configuration, Dockerfiles,
  and other assets. Do not reach outside the build directory through relative
  paths, absolute paths, or symlinks.
- Stage source files, pinned revisions, toolchain definitions, and imported
  artifacts inside the build directory before invoking `vm image build`.
  Compile image-owned binaries inside the image recipe, after cache lookup;
  do not add host compilation or a separate binary cache ahead of the image
  build. Explicit parent images and imported immutable artifacts remain valid
  dependencies. Do not use `--no-cache` as a substitute for tracking inputs.
- Managed parent images remain explicit dependencies. Build changed parents
  before their children; a child build does not rebuild its parent.

## User-facing documentation

- Assume that `vm` is in `PATH` for all user-facing documentation and command
  examples. Invoke it as `vm`; do not expose checkout-specific executable paths
  such as `build/bin/vm`.
- This presentation rule does not change the local-development and VM-operation
  rules for agents working inside the repository.

## Go tests

- Go tests must test Go code and behavior. Do not use Go tests to inspect,
  execute, or assert the contents or behavior of the `Justfile` and its recipes.
- Tests outside `examples/` must not inspect, execute, or assert repository
  examples. Go packages owned by an example may test their own Go code.
- Keep required test fixtures local to the package that owns the test, using
  test-specific files under `testdata/` when file-backed inputs are necessary.
- Validate examples and development recipes through their own explicit
  workflows rather than making `go test ./...` depend on them.

## VM operations

- For library and example development that exercises already-supported `vm`
  behavior, use the installed `vm` from the development host's `PATH`. First
  inspect `systemctl --user show vm-daemon.service -p MainPID -p ExecStart` and
  confirm that `command -v vm` resolves to the client matching that daemon.
  Stop and report a mismatch; never substitute a checkout-built client for
  real host VM operations. Use the repository's normal library and example
  workflows and clean up every VM they create, including after failures.
- Use the repository-local `$deploy-vmctl-vm` skill only when testing vmctl
  itself or a feature that requires the checkout-built `build/bin/vm`, may
  restart or replace the daemon under test, changes setup or host dependencies,
  exercises state/schema migration, or is not supported by the installed host
  `vm`. A library or example that depends on such an unmerged vmctl change also
  belongs in the disposable outer VM.
- The skill owns the disposable outer-VM workflow and launches
  `library/vmctl-dev-amd64:latest`, a doctor-verified Ubuntu 26.04 amd64 development
  image with the current published `vm` build, Go, `just`, `ripgrep`, complete
  image-build dependencies, and at least 200 GiB of root filesystem space. Use
  the client matching the development host's daemon only to launch, inspect,
  enter, and remove that outer VM; it remains infrastructure rather than the
  binary under test.
- For nested vmctl development, transfer the checkout into the outer VM, build
  it there with `just build`, and use only its checkout-built `build/bin/vm` for
  inner image builds and VM operations. Never use the installed guest copy of
  `vm` as the binary under test.
- Use `library/vmctl-dev-amd64:latest` as the default outer test image unless the
  behavior under test requires another OS or architecture. Always remove the
  disposable outer VM through `$deploy-vmctl-vm` after testing, including after
  failures.
- Launch the outer test VM with KVM acceleration and host CPU passthrough so
  nested virtualization reaches the guest. Before running an inner VM test,
  verify that `/dev/kvm` exists and is readable and writable inside the outer
  VM. Do not silently fall back to TCG for these nested tests; stop and report
  unavailable nested KVM instead.
- Never invoke Packer, QEMU, `qemu-img`, or another underlying image-builder or
  hypervisor tool directly. Do not create manual disks, overlays, config drives,
  or one-off VM launches to bypass the `vm` CLI, including for debugging or
  verification.
- If the `vm` CLI cannot perform a required workflow, stop and report the CLI
  limitation instead of working around it with lower-level tools.

## Client packages

- Reserve `internal/clients/` for adapters that directly invoke or communicate
  with third-party tools. Keep internal orchestration, discovery, validation,
  readiness, and domain logic outside `internal/clients/`, even when tests use
  mocks or dry-run implementations for that logic.

## Stack YAML schema

- Obtain explicit approval from the repository author before adding, removing,
  renaming, moving, or nesting any stack YAML field, or changing a field's type,
  default, required/optional status, validation, or meaning.
- Present the exact proposed YAML shape and identify where every affected field
  belongs before implementation. Include compatibility or migration behavior
  for existing stack files in the approval request.
- After approval, keep the parser, normalized output, validation, documentation,
  examples, and tests aligned with the approved schema.

## Version control

- Do not push commits or branches automatically. Run `git push` only when the
  user explicitly asks to push the current work; do not infer permission from
  an earlier request or from permission to commit.
- Cryptographically sign every commit intended for the `vmctl` remote by using
  `git commit -S` with the user's configured signing key. Before an authorized
  push to `vmctl`, verify that every outgoing commit has a valid signature and
  do not push if any commit is unsigned or has an invalid signature.
- Do not amend, rebase, or otherwise rewrite unsigned commits merely to add
  signatures. Report the affected commits and obtain explicit authorization
  for the required history-rewriting Git operations.

## Error handling

- Validation and other fallible operations must return an `error` as their
  final result; use only `error` when there is no successful result to return.
  A `nil` error means success. Never use a boolean, status code, sentinel value,
  or empty result in place of an error for a failed operation. Boolean predicates
  are appropriate only for ordinary questions with no failure to diagnose.
- Validation errors must preserve the specific failed condition and relevant
  expected/actual values, resource identifiers, and ownership context. Use the
  repository's structured diagnostics and wrap underlying errors so `errors.Is`
  and `errors.As` work. Do not collapse a diagnostic error into `false` or discard
  its cause. At a protocol boundary, explicitly handle and log the diagnostic
  once before translating it into the required wire status; preserve the wire
  contract without losing the internal error. This applies to packet paths too.

- Every function or method that calls another function which can return an
  error must either return an `error` as its final result or fully handle the
  error at that boundary. Handling means rendering it once at a command or
  process boundary, logging it as a recoverable warning before continuing, or
  sending it as a terminal asynchronous error before exiting. This requirement
  also applies when a language- or interface-mandated signature, such as
  `main()`, `Error() string`, a deferred callback, or a goroutine entry point,
  cannot return an error. Do not discard an error with `_` or convert it only
  into a status, boolean, empty value, log message, or user-facing string.
- Providers must classify every OS, third-party, transport, and protocol error
  into the repository's structured diagnostic error type at the provider
  boundary. Preserve the original cause with wrapping so `errors.Is` and
  `errors.As` continue to work; never return only a provider status or message.
- At probe provider boundaries, invalid configuration, unavailable dependency,
  and protocol-violation sentinels are terminal. Transport-unavailable
  sentinels are retryable. Cleanup-failed sentinels are recoverable only when
  the owning runner logs the failure as a warning immediately before retrying.
- Asynchronous runners own retry policy. For each error, decide whether it is
  terminal or recoverable: send a terminal error on the runner's error channel
  and exit, or log a recoverable error as a warning and continue. Never log an
  error that will also be sent or returned as terminal.
- Treat user-facing errors as product output. Write a short plain-language
  summary followed by indented, labeled context and an actionable `hint:` when
  one exists. Omit `hint:` entirely when the hint is empty.
- Use precise labels that explain the value, such as `expected path:` rather
  than a generic `path:` when reporting a missing expected file.
- Return errors from lower layers instead of printing or logging them. Render
  each terminal error exactly once at the command boundary; do not log an error
  and also return or send it as terminal.
- Classify OS and third-party failures at the nearest semantic boundary and
  wrap the original cause so `errors.Is` and `errors.As` continue to work.
- Use the repository's structured diagnostic error type for user-facing
  failures. Its `Error()` method is the default human renderer. When a failure
  has an actionable hint, render the hint and keep the wrapped cause available
  for inspection. When no actionable hint exists, render the wrapped cause as
  labeled `system error:` context instead of hiding it.
- Keep messages deterministic, preserve approved wording, and add exact-output
  tests for new or changed diagnostics. Never include secrets or resolved
  credential values in errors, hints, or debug context.
- Route short-lived managed batch commands through `internal/subprocess` so an
  opted-in failed invocation can produce an owner-only debug artifact. Do not
  use that capture path for interactive sessions, guest payload commands,
  stdin, or long-lived background processes.
- Treat `VM_SUBCOMMAND_DEBUG_DIR` artifacts as potentially sensitive literal
  subprocess records. Never add the child environment to them, and attach a
  log path to a diagnostic only after the file was durably written.
