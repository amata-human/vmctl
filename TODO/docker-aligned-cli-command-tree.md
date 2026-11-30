<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Docker-aligned CLI command tree

Status: in progress

Phase 1 implements the approved 1:1-intent surface: Docker-style top-level
machine lifecycle and image-registry commands, `vm image rm`, and repository
migration away from the superseded `list`, `destroy`, `freeze`, `unfreeze`,
and `image delete` spellings. Machine lifecycle commands also live under
`vm machine`. Image save/load and network connect/disconnect/rm are available
as aliases. The broader Compose-aligned stack expansion remains planned.

Priority: HIGH

## Motivation

The `vm` command tree has grown one feature at a time and now uses several
names and nesting rules that differ from the familiar Docker CLI model. Machine
operations are mostly top-level commands, image operations are partly
top-level and partly grouped, and equivalent destructive or interactive
operations use inconsistent verbs such as `destroy`, `delete`, `remove`,
`shell`, `attach`, and `detach`.

Stack commands should similarly follow the Docker Compose vocabulary wherever
the VM lifecycle has an equivalent operation. Users should be able to predict
`vm stack` commands from `docker compose` without the implementation pretending
that a VM is a container or adding commands with no meaningful VM semantics.

The redesign should establish one coherent command API before the first stable
release rather than preserve accidental spellings indefinitely.

## Scope

- Organize machine, image, network, stack, host, and future volume operations
  under consistent singular resource groups.
- Provide a Docker-aligned set of intentional top-level shortcuts for common
  machine and image operations.
- Use Docker verbs for equivalent operations, including `ps`, `rm`, `pause`,
  `unpause`, `ls`, `connect`, `disconnect`, `save`, and `load`.
- Make `vm stack` follow Docker Compose command names, service selection, and
  argument ordering where an equivalent stack operation exists.
- Add stack-wide wrappers for existing machine lifecycle, log, health, and
  guest-command behavior when their ownership and failure semantics are clear.
- Build grouped commands and top-level shortcuts from shared command
  definitions so help, routing, execution scope, and completion cannot drift.
- Update every checked-in script, workflow, test, example, and user-facing
  document atomically with the new tree.
- Publish an exact old-to-new invocation table in release notes and durable CLI
  documentation.

## Compatibility posture

Breaking CLI changes are explicitly allowed. Implementation does not require a
deprecation release, compatibility aliases, or continued acceptance of every
old spelling. Old commands may be removed in the same change that introduces
their replacements.

This permission applies only to the CLI command tree, command names, option
placement, and positional argument order covered by this plan. It does not
authorize changes to stack YAML fields or meaning, SQLite state, `.vmi`
artifacts, network-pair tokens, daemon protocols, or runtime ownership. The
stack YAML schema remains unchanged unless separately proposed and explicitly
approved under the repository's schema policy.

## Non-goals

- Implementing every Docker or Docker Compose command regardless of whether it
  has a useful VM equivalent.
- Renaming machines to containers or stacks to Compose projects in product
  vocabulary or durable state.
- Emulating the Docker API, Docker contexts, Dockerfiles, Compose YAML, Swarm,
  BuildKit, or container process semantics.
- Adding Compose interpolation, multiple-file merge behavior, profiles,
  scaling, watch mode, or Compose file discovery.
- Changing lifecycle, reconciliation, cleanup, readiness, or image-publication
  semantics merely to resemble Docker output.
- Retaining duplicate command implementations for grouped and shortcut forms.
- Changing the stack YAML schema as part of the command-tree refactor.

## Proposed CLI and data model

### Resource-oriented commands

The canonical resource groups should be singular, matching Docker's management
command convention while retaining VM domain vocabulary:

```sh
vm machine <command>
vm image <command>
vm network <command>
vm stack <command>
vm host <command>
vm volume <command>
```

These machine commands are available in the current CLI.

| Earlier command | Grouped command | Top-level command |
| --- | --- | --- |
| `vm create` | `vm machine create` | `vm create` |
| `vm list` | `vm machine ls -a` | `vm ps -a` |
| `vm run` | `vm machine run` | `vm run` |
| `vm start` | `vm machine start` | `vm start` |
| `vm stop` | `vm machine stop` | `vm stop` |
| `vm restart` | `vm machine restart` | `vm restart` |
| `vm kill` | `vm machine kill` | `vm kill` |
| `vm freeze` | `vm machine pause` | `vm pause` |
| `vm unfreeze` | `vm machine unpause` | `vm unpause` |
| `vm shell` | `vm machine shell` | `vm shell` |
| `vm logs` | `vm machine logs` | `vm logs` |
| `vm inspect` | `vm machine inspect` | `vm inspect` |
| `vm destroy` | `vm machine rm` | `vm rm` |
| `vm clone` | `vm machine clone` | `vm clone` |
| `vm health` | `vm machine health` | `vm health` |

`vm ps` and `vm machine ls` show running and frozen VMs by default. Use
`-a` to include stopped VMs. Publishing is available at the top level through
`vm publish` and `vm unpublish`.

The current CLI provides these image and network commands.

| Earlier command | Docker-style command | Rationale |
| --- | --- | --- |
| `vm image list` | `vm image ls` | Match `docker image ls`. |
| `vm image delete` | `vm image rm` | Use one destructive resource verb. |
| `vm image export` | `vm image save` | The managed `.vmi` operation saves an image artifact rather than exporting a machine filesystem. |
| `vm image import` | `vm image load` | The operation loads a managed image artifact rather than importing a root filesystem tar. |
| `vm network list` | `vm network ls` | Match the resource-list convention. |
| `vm network destroy` | `vm network rm` | Use one destructive resource verb. |
| `vm network attach` | `vm network connect` | Match Docker's network-to-runtime relationship. |
| `vm network detach` | `vm network disconnect` | Match Docker's inverse verb. |
| nested `list` / `remove` commands | nested `ls` / `rm` commands | Keep link and pair resource verbs consistent. |

VM-specific operations such as image layers, network export, network
reconciliation, links, pairing, machine cloning, health probes, and live port
publication remain available under their owning resource even when Docker has
no direct equivalent.

### Compose-aligned stack commands

`vm stack` remains the product name, but its equivalent operations should use
Docker Compose vocabulary and accept optional stack service keys in the same
position users expect:

```sh
vm stack -f vm.yaml config
vm stack -f vm.yaml build [SERVICE...]
vm stack -f vm.yaml create [SERVICE...]
vm stack -f vm.yaml up [SERVICE...]
vm stack -f vm.yaml ps [SERVICE...]
vm stack -f vm.yaml logs [SERVICE...]
vm stack -f vm.yaml exec SERVICE COMMAND [ARG...]
vm stack -f vm.yaml start [SERVICE...]
vm stack -f vm.yaml stop [SERVICE...]
vm stack -f vm.yaml restart [SERVICE...]
vm stack -f vm.yaml kill [SERVICE...]
vm stack -f vm.yaml pause [SERVICE...]
vm stack -f vm.yaml unpause [SERVICE...]
vm stack -f vm.yaml rm [SERVICE...]
vm stack -f vm.yaml down
```

`config --quiet` is the candidate replacement for the separate `validate`
verb. Existing `build`, `up`, `ps`, `stop`, and `down` semantics remain the
baseline. New stack wrappers must reuse existing application services,
dependency ordering, ownership checks, error classification, and reverse
shutdown ordering rather than invoke top-level CLI commands recursively.

Commands such as Compose `run`, `attach`, `cp`, `scale`, `watch`, `wait`,
`events`, `stats`, `top`, `pull`, `push`, and `publish` are not accepted merely
because Compose exposes them. Each requires an existing VM semantic or a
separate approved design. In particular, a one-off stack `run` cannot be added
until its machine identity, disk lifetime, networking, cleanup, and stack
ownership are defined.

### Command definitions

The CLI should have one declarative command specification per semantic
operation. That specification owns:

- canonical resource path and intentional top-level shortcuts;
- usage text, arguments, flags, and aliases;
- local, daemon, worker, and process execution scope;
- completion for resource names and stack service keys; and
- the shared handler or application-service request.

Grouped commands and shortcuts are projections of the same specification.
They must not copy option lists, usage strings, routing wrappers, or handler
closures. No new persistent data model is required.

## Implementation phases

1. Approve the canonical resource groups, verb mapping, top-level shortcut set,
   stack parity subset, and removal policy.
2. Introduce shared command specifications and generate grouped commands,
   shortcuts, help paths, execution scopes, and completion routes from them.
3. Move existing machine, image, and network operations to the approved names
   without changing application-service behavior.
4. Add Compose-aligned stack wrappers for existing lifecycle, exec, logs,
   health, and selection behavior, including deterministic partial-failure
   handling.
5. Remove obsolete commands that are not intentionally retained, and add
   concise migration diagnostics only where they materially help users.
6. Update recovery scenarios, CLI tests, completions, workflows, examples,
   documentation, release notes, and shell snippets in one coordinated change.
7. Transfer the accepted command contract and mapping into durable CLI
   documentation, then remove this TODO and its roadmap entry.

## Verification strategy

- Golden tests for root and resource-group help, usage, command ordering,
  aliases, and option placement.
- Table-driven tests proving every grouped command and top-level shortcut
  reaches the same handler with the same parsed request and execution scope.
- Negative tests proving removed spellings fail deterministically and never
  route to a similarly named operation.
- Completion tests for root commands, groups, machine/image/network names,
  stack service keys, and command-specific positional arguments.
- Stack tests covering empty and selected service sets, dependency expansion,
  reverse shutdown, partial failures, terminal versus recoverable errors, and
  exact diagnostics.
- Recovery-matrix registration for every renamed or newly aggregated mutating
  command.
- Explicit repository workflows that reject obsolete invocations in scripts,
  documentation, and examples without making Go tests inspect those files.
- Normal, recovery-tagged, race, vet, static-analysis, build, and L0 functional
  acceptance after the tree migration.

## Acceptance criteria

- Root help presents a coherent resource-oriented tree and the approved
  Docker-style shortcuts.
- Equivalent machine, image, and network operations use consistent Docker
  verbs and argument order.
- `vm stack` uses Compose vocabulary for every approved equivalent operation
  and consistently selects stack service keys.
- A semantic operation has one parser specification and one handler regardless
  of how it is reached.
- Help, completion, diagnostics, docs, examples, workflows, and tests contain
  no obsolete command paths except an intentional migration reference.
- Breaking changes and their replacements are listed explicitly in release
  notes; no compatibility alias or deprecation period is required.
- Stack YAML, persistent state, image artifacts, pair tokens, daemon protocols,
  and runtime behavior remain compatible unless changed by another approved
  plan.

## Risks

- Docker vocabulary can imply container semantics that VM lifecycle cannot
  honestly provide.
- Immediate command removal can break automation outside this repository even
  when the migration table is complete.
- Too many convenience shortcuts can recreate the same drift under a new set
  of names.
- Stack-wide operations can hide partial success unless selection, ordering,
  and error aggregation are explicit.
- `exec`, `run`, `rm`, `save`, and `load` are especially easy to make familiar
  in name but surprising in behavior.
- Landing after a stable release would conflict with the intended 1.x CLI
  compatibility posture.

## Unresolved decisions

- Whether `vm stack validate` is removed in favor of `vm stack config --quiet`.
- Which proposed stack wrappers have sufficiently clear semantics for the
  first migration, especially `create`, `rm`, `exec`, and aggregated logs.
- Whether removed spellings receive targeted migration diagnostics or only the
  ordinary unknown-command error.
- The latest acceptable landing point relative to the first stable release.
