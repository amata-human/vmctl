<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Image-build failures and subcommand debug logs

`vm image build` preserves a failure bundle by default, including failures
during recipe inspection or parent resolution before Packer starts. The
ordinary diagnostic identifies the failing phase, includes the command when a
subprocess ran, and prints a `failure bundle:` path under
`<state-directory>/failures/image-build/`. Open
that file to inspect the captured output and error details. If saving the bundle
fails, the diagnostic reports the save error instead of a bundle path.

Each bundle retains up to 4 MiB of subprocess transcript and 64 KiB of failure
diagnostic, plus bounded metadata. Large transcripts preserve their beginning
and end with omission counts. Up to ten bundle files are kept; saving a new
failure removes the oldest retained bundles as needed. Successful builds create
no bundle. Cancellation also preserves the evidence already collected before
the build returns.

Bundles include phase names, failing commands and captured stdout/stderr when a
subprocess ran. They redact known build-variable values from recorded arguments,
output and diagnostics. They do not record the environment or stdin, and do not
collect guest files or preserve the builder VM. Unknown credentials printed by
tools can still appear, so review a bundle before sharing it. Bundle files use
`0600` permissions and their directory uses `0700`.

## Clean up saved failures and unused images

Let image builds, imports, and exports finish before pruning.

Remove saved image-build failure bundles and unused, non-current image versions:

```sh
vm system prune
```

Add `-a` or `--all` to also remove unused current image versions and their tags:

```sh
vm system prune -a
```

Both commands delete eligible files immediately and report the number of image
versions and failure bundles removed. Images used by any machine, including a
stopped machine, and required backing disk layers are preserved. Machines, networks,
and volumes are preserved too.

Cleanup applies only to the selected state directory. To choose one explicitly:

```sh
vm --state-dir /path/to/state system prune -a
```

Copy any failure bundles you want to keep outside the state directory before
pruning. Optional literal logs configured with `VM_SUBCOMMAND_DEBUG_DIR` have
separate retention; remove those files yourself when they are no longer needed.

## Optional literal subcommand records

Set `VM_SUBCOMMAND_DEBUG_DIR` to a private directory when literal
managed-subcommand details are needed in addition to the default build bundle:

```sh
VM_SUBCOMMAND_DEBUG_DIR=.state/debug/subcommands \
  vm --state-dir .state image build -t demo/base ./base
```

The value is a directory path, not a boolean. An unset or empty value disables
these optional literal records; default image-build failure bundles remain
enabled. Successful commands do not validate or create this directory and do
not create literal logs.

When an eligible command fails, Vmctl creates the directory as `0700` if needed
and writes one unique `0600` log. Existing configured directories must be
owned by the current user, have exactly `0700` permissions, be directories,
and contain no symbolic-link path component. A successfully written artifact
is shown in the ordinary structured diagnostic:

```text
vm: image build failed
  build directory: /work/images/base
  builder: packer
  debug log: .state/debug/subcommands/20260815T183012.123456789Z-packer-build-a1b2c3d4e5f6.log
```

If the subprocess fails but the directory or log is unsafe or unwritable, the
primary failure remains primary and the diagnostic instead includes a
controlled `debug log failure:` field. Partial log files are removed.

## Contents and sensitivity

Each optional literal artifact records:

- the controlled operation name;
- the exact executable and JSON-encoded argument vector;
- the absolute working directory;
- UTC start and finish timestamps;
- exit status, signal, or start failure; and
- literal combined stdout/stderr bytes.

Valid UTF-8 output is stored directly. Other byte sequences are stored as
base64 with the original byte count. Argument vectors use non-shell-evaluating
JSON; if any argument is not valid UTF-8, every argument is base64-encoded in a
`base64-json` vector so the original bytes remain recoverable. The child
environment is never recorded by the logger itself. However, a subprocess may
print credentials from its own environment or inputs, and arguments or host
paths may also be sensitive. Treat every debug log as sensitive and review it
before sharing.

Capture combines stdout and stderr in observed write order. Output up to 16 MiB
is retained exactly. For larger output, the artifact retains the first 8 MiB
and final 8 MiB and records the original, captured-prefix, captured-suffix, and
omitted byte counts. This bounds memory use during long streamed Packer builds
while preserving startup context and the final failure. Operators remain
responsible for retention and deletion of these optional literal records;
Vmctl does not rotate, upload, or automatically remove them. Default image-build
bundles have the separate ten-file retention limit described above.

## Eligible and excluded commands

The capture boundary covers short-lived managed batch commands:

- Packer initialization and builds, while preserving their normal streamed
  stdout and stderr;
- `qemu-img` overlay creation and disk conversion;
- the QEMU launcher process;
- managed networking and TAP-helper commands; and
- host-setup helper commands.

It deliberately excludes:

- interactive `vm shell` SSH sessions;
- SSH and QEMU guest-agent probe commands, because they are guest payloads;
- stdin and remote commands supplied by the user; and
- detached or long-lived namespace-holder processes.

QEMU's ordinary runtime log remains separate. The debug artifact covers only
the managed launcher invocation when it fails.
