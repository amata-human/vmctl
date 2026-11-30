<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Testing contract

The repository uses several test layers because no single layer can establish
the behavior of a local-first lab infrastructure tool. Statement coverage is
supporting evidence, not the acceptance target. Full acceptance must cover
host-local machine orchestration and the guest-transparent network boundary
between independently managed lab hosts.

## Test levels at a glance

The internal and host-safe integration suites are both Go suites. They do not
mean literally zero system calls: these tests may use temporary files, local
SQLite databases, loopback or Unix sockets, and child test processes. They do
not invoke QEMU, Packer, `ip`, `wg`, `systemctl`, AppArmor, Docker, or a remote
registry; they do not mutate the host network, service manager, security
policy, or ambient VM state.

| Level | Purpose | Real effects | Local command | Automation |
| --- | --- | --- | --- | --- |
| Formatting | Canonical `gofmt` output for every checked-in Go source file, including build-tagged files | Source files only when applying formatting; the check is read-only | `just fmt`, `just check-fmt` | Every pull request and `main` push |
| Short | Package, state, service, CLI, adapter-construction, and simulated workflow behavior in the normal production build | Temporary per-test files, SQLite, local sockets, and controlled child helpers only | `just test-short` | Every pull request and `main` push |
| Host-safe | The short suite plus fail-before, fail-after, cleanup recursion, and clean-retry convergence using the test-only action controller | Same host-safe boundary as the short suite | `just test` | Every pull request and `main` push |
| Race | Concurrency diagnostics across the host-safe Go packages | Host-safe race-detector output | `just test-race` | Every `main` push, manual dispatch, and tagged release |
| Static | Gosec, vet, Staticcheck, and compilation of every command | Host-safe analysis and build output | `just check-static`, `just build` | Every pull request and `main` push |
| Example contracts | Definition validation and host-safe behavioral contracts owned by repository examples | Temporary files and controlled child processes documented by each test | `just check-examples [name]`, `just test-examples [name]` | Definitions in required CI; host-safe tests in `just check-ci` and releases, plus `main` pushes and manual dispatch |
| Opt-in host integration | One explicitly selected real host or remote boundary | Only the named test's documented host mutation or remote access | Test-specific environment variable or Just target | Manual |
| L0 functional acceptance | Real client/daemon configuration, QEMU, Packer, Distribution compatibility, registry transfer, namespaces, AppArmor, WireGuard/VXLAN, PXE, guest boot, networking, and power control | Dedicated amd64 host with required vhost-vsock and TUN devices; KVM when available and TCG otherwise | `just test-acceptance <key>` | Manual with an explicitly supplied library-root digest |
| L1 host compatibility | Clean operating-system setup, repeated doctor and daemon setup, user-service activation, and one read-only daemon command | One L1 VM per supported or qualified OS, using KVM when available and TCG otherwise; no L2 guest or image build inside L1 | `just test-compat <base>` | After pushes to `main` on NVIDIA runners; outside the PR and merge-queue gate |
| Full aggregate | Every host-safe test followed by direct-host L0 functional acceptance | Host-safe effects followed by the L0 boundary above | `just test-full` | Manual on a prepared amd64 host |
| Reusable-library acceptance | Per-image boot and functional contracts plus explicit multi-image composition | Direct VM stacks on a KVM host | `just test-library <key>` | Manual |

The host-safe and real-system suite entry points are:

```sh
just test-short
just test
just test-acceptance <key>
just test-compat <base>
```

Each step increases scope. `test-short` exercises the normal production build,
including both the main module and the separate catalog-builder module. `test`
adds the recovery-instrumented host-safe build, `test-acceptance`
dispatches one complex product case directly on a prepared host, and
`test-compat` verifies clean-host preparation in one L1 operating system.
`test-full` runs the complete host-safe layer followed by L0 acceptance; L1
compatibility remains a separate OS matrix.

The shared GitHub Actions environment-preparation action delegates its
repository-owned work to `just ci-prepare-vm-host`. That recipe is intended
only for disposable CI or test hosts; never run its checkout-built `vm`
against the development host's real VM state.

Reusable images have a separate discoverable suite:

```sh
just test-library-list
just test-library agents/vmctl/host-ready
just test-library bmc/redfish-power
just test-library network/pxe/services
just test-library network-stack
```

The reusable-library catalog maps each root or capability image to a stack and
assertion script. Run the selected contract explicitly on a KVM host after the
required `latest` images are available in local state. The manual publication
workflow builds and pushes one selected image; it does not fan out or run the
acceptance matrix.
The BMC case derives a fixture image, starts a paired target and BMC, and proves
that authenticated Redfish `ForceRestart` reaches vmd through the packaged
virsh shim and changes the target's boot ID. The separate `network-stack` case
uses the selected local root, DHCP, NAT, and PXE images and exercises
them together when explicitly requested; missing-image pulls are opt-in. Library results do not belong to the L0
functional or L1 compatibility matrix.

Examples expose their own imported Just recipes and discover tests from
`examples/*/tests/*/test.sh`:

```sh
just test-examples-list
just check-examples
just check-examples test-support/error-reporting
just test-examples
just test-examples test-support/error-reporting
```

The definition check validates either the complete catalog or one selected
test without executing it. Required CI checks the complete catalog. The
separate **Example tests** workflow executes all tests after every push to
`main` and on manual dispatch. `just check-ci` also executes the host-safe
example contracts, and tagged releases run that aggregate. VM example
acceptance is supplemental and remains separate from these host-safe gates.

The compatibility workflow creates one L1 job for each of
Debian 13, Ubuntu 22.04, Ubuntu 24.04, Ubuntu 26.04, and Rocky 10.2. At most
three jobs run concurrently. Every cell installs the candidate, runs `vm setup`
and `vm doctor` twice, verifies the user daemon, and sends `vm network list`.
It does not execute functional tests or start an L2 guest.
L1 runs only after pushes to `main`, on NVIDIA runners (`nv-cpu-general`,
`linux-amd64-cpu16`). Changed image inputs are published before the compatibility
matrix consumes the images. PR and merge-queue checks do not invoke L1.

The reusable L0 workflow accepts an exact AMD64 Ubuntu root OCI manifest
digest from its caller and creates one job per functional acceptance case. The
`project-config` case verifies checked-in configuration discovery and daemon
snapshot delivery without booting a guest.
Bootable image-building cases layer on that pulled local root. OCI registry compatibility boots that root, runs the pinned
official Distribution binary in the guest, and exercises scaled legacy and v3
round trips. Registry transfer uses a separate registry VM and a CLI-built
4 GiB + 1-byte raw layer to cross the production chunk boundary. Those jobs
run directly on assigned amd64 hosts, use KVM when it is
available, and exercise the product's QEMU TCG fallback when it is not.
While the assigned CI pool lacks KVM, `stack-network-link`,
`network-pairing`, and `devices` carry explicit KVM requirements. The acceptance runner logs
a warning and skips them when it detects TCG; under KVM they run normally and
every failure remains blocking. Run the affected annotated cases on a prepared local
KVM host with `just test-acceptance "stack-network-link network-pairing"`
before merging a change that affects either network path; remove the annotations when
KVM CI is available.

The host-safe portion of the pull-request gate is:

```sh
just install-check-tools
just check-ci
```

That gate begins with the canonical Go formatting and MIT header
contracts, then runs the internal, recovery, vet, and build checks. The GitHub
workflow keeps the build and unit tests in one required job, runs the
formatting, recovery, static-analysis, and repository checks in parallel,
validates example test definitions, and joins the parallel results into the
**Host-safe and static checks** required job. The L1 matrix is independent and
runs only after pushes to `main`; it is not a pull-request or merge-queue gate.
The local `just check-ci` aggregate additionally runs host-safe example tests.
It does not run L1; use `just test-compat all` on a prepared disposable host.

The race suite takes approximately eight minutes and is not a pull-request or
merge-queue gate. The separate **Race tests** workflow runs `just test-race`
after every push to `main` and supports manual dispatch. Tagged releases run
the same recipe after the required core validation, so release candidates
retain race-detector coverage.
The gosec gate requires every inline suppression to name the suppressed rule
and explain why the flagged operation is safe. The one-time installer writes
the pinned gosec and Staticcheck binaries under the ignored `build/tools/`
directory; both required GitHub workflows install those versions before
running the gate.

The required GitHub statuses are **Build and unit tests** and **Host-safe and
static checks** in the **Required CI** workflow. Repository administrators must
add both statuses to the `main` branch ruleset; a workflow file creates checks
but cannot by itself prevent a merge.
L0 and L1 are not merge gates. L0 runs through manual dispatch or its reusable
workflow with an explicit root digest. L1 runs only on pushes to `main`, with
changed compatibility images built before the matrix consumes them. Neither
workflow has a scheduled trigger. Both use KVM when available and TCG otherwise,
subject to each case's KVM requirements. Library publication and acceptance are
manual, and library builds require KVM.

## Required layers

### Pure unit tests

Deterministic parsing, encoding, identity, validation, and formatting belong in
small package-local tests. These tests should cover valid round trips,
boundaries, malformed input, and stable user-facing errors. Examples include
MAC derivation, probe durations, image manifests, pairing tokens, project
configuration, and diagnostic rendering.

### State and migration tests

SQLite behavior is tested through real temporary databases, not mocked SQL.
Tests cover fresh state, round trips, restrictive references, transactional
rollback, concurrency, deletion, corruption, and upgrades from the preceding
accepted migration. A new migration must update the fresh-schema assertion and
add an upgrade fixture before production readers depend on the new shape.

### Orchestration tests

Lifecycle and CLI tests use narrow fakes at external boundaries while retaining
real domain and state behavior. They assert mutation order, rollback,
idempotency, dependency closure, standard streams, exit status, and structured
diagnostics. A fake should model an external boundary, not reimplement the
production algorithm under test.

Operation tests exercise direct resource-service methods and inject failures
at external and durable-state boundaries. For every workflow, tests prove:

- resolution and validation failures leave SQLite, files, runtime, and
  remote systems unchanged;
- race-sensitive prerequisites are rechecked at the mutation transaction;
- every ordered external effect either converges on retry, is compensated in
  reverse order, or leaves durable incomplete state for reconciliation;
- the primary classified cause survives compensation failure, with cleanup
  failures retained as related causes;
- a post-mutation observation failure preserves the successful mutation and
  reports the required inspect or reconcile action; and
- reconciliation cannot overwrite declared configuration from stale runtime
  observations.

The cross-resource operation and recovery contract is recorded in
[operations.md](operations.md).

### Lifecycle model conformance

Production boot decisions and saved-state transitions run through the pure
`stepBoot` reducer. `TestBootCoreExhaustive`, included in the ordinary Go suite,
uses breadth-first search to enumerate bounded requests, provider outcomes,
failures, and delayed results. It checks each reached state and edge and requires
fault-free recovery from every reached pending state. No operation scenario list
is needed.

```sh
go test ./internal/lifecycle -run '^TestBootCoreExhaustive$' -v -count=1
```

An opt-in runner exports this Go-discovered graph and checks independent TLA+
properties over its edges. With Java, Python 3, Go, and `TLA_TOOLS_JAR` pointing
to the tools JAR, run from the repository root:

```sh
python3 spec/lifecycle/check_go_core.py --tools-jar "$TLA_TOOLS_JAR"
```

The [lifecycle validation guide](../spec/lifecycle/README.md) defines the bounds,
environment assumptions, API, and checked properties. The ordinary Go suite
needs no Java installation. Generated graph modules and TLC logs stay outside
the checkout; the TLC runner is separate from the required CI gate.

Recovery-tagged sampled traces additionally exercise real temporary SQLite and
dry QEMU integration. `check_go_traces.py` checks those adapter traces against
the standalone design model. Those checks supplement core exploration and do
not establish conformance for all Go executions or model lock contention.

### Tool-adapter and simulated integration tests

Every production third-party executable or protocol is isolated behind a thin
semantic package. Code above that boundary passes typed intent and does not
construct arguments or parse tool output. Repository checks enforce imports of
`internal/subprocess` and construction of `os/exec` commands at the approved
tool and process boundaries. Internal
discovery code may use `exec.LookPath`, which locates an executable without
invoking a third-party process.

Stateful dry tool implementations run the real application and CLI workflows
against real temporary SQLite and filesystem state. They record deterministic
typed actions and support failures before an effect, after a partial or
ambiguous effect, during observation, and during cleanup. Tests assert durable
state, action order, diagnostics, retry, and reconciliation instead of treating
the simulator's internal implementation as the behavior under test. Dry tool
implementations are test infrastructure and do not define a public CLI dry-run
mode.

The daemon transport tests exercise owner-only Unix sockets, peer identity,
working-directory and environment forwarding, descriptor-backed standard
streams, exit status, service-unit rendering, and clean shutdown. The QEMU dry
client drives machine lifecycle integration. The IP dry client
drives namespace, bridge, TAP, and network-export lifecycle integration,
including rollback after injected pre-effect publication failure. Both suites
use real temporary SQLite state; live adapter tests retain exact command and
descriptor-boundary construction inside the owning tool package.
The WireGuard dry client drives pair reconciliation, observation, and removal
against real pair and network records, while its live-package tests own exact
`wg` construction, typed peer-stat parsing, and IP-link composition.
The combined external-tool CLI fixture builds an image with dry Packer, creates
its overlay with dry `qemu-img`, starts it with dry IP/QEMU clients, and opens a
dry SSH session while using real temporary SQLite and filesystem state. It also
proves retry convergence after an ambiguous Packer result and a pre-effect
overlay failure. Host setup tests compose the APT, APT-repository, AppArmor,
udev, module, and ACL dry clients and assert typed effects and stop boundaries.

The getting-started simulated integration suite executes the documented CLI
journey against package-local stack fixtures. It explicitly builds the reusable
Ubuntu root, authorizes the format-0.2 NAT and DHCP child builds, and proves
that plain later `stack up` calls reuse those catalog images. It also covers
host readiness output, validation and normalized configuration, stack and
per-machine lifecycle, guest shell commands, port publication, imperative
networks, adding a second node, two independent host state directories
exchanging pair tokens, explicit pair reconciliation, and the cross-host guest
ping command. The independent state directories model the lab contract:
pairing joins selected Ethernet segments without creating global stack or
placement state. The suite verifies real catalog state and typed Packer,
`qemu-img`, IP, QEMU, SSH, and WireGuard action traces without invoking those
host tools.

The same journey has a recovery matrix at semantic external-effect
boundaries. It proves that an ambiguous second image build creates no stack
resources, partial machine creation retains the completed dependency, retry
does not restart machines after a readiness observation failure, a partially
completed stack teardown resumes safely, and configured pairing converges
after an injected WireGuard failure. Cleanup cases combine a primary QEMU
start failure with a TAP deletion failure, then with simultaneous TAP and
namespace-stop failures. They assert exact CLI diagnostics, every attempted
cleanup action, preserved namespace anchors and runtime state, deterministic
multi-cause retention, and convergence on retry. Each case asserts both
durable catalog state and dry-client actions before and after retry.

### Generated and custom recovery cases

Mutation effects use `action.Do` or `action.DoValue` with a required human
description. Recovery builds discover the ordered plan for the current code,
then inject before and after each occurrence and retry from a fresh client or
process. Descriptions explain traces; they are not stable action IDs, and test
targets are regenerated from each baseline run.

Failure-only cleanup plans are explored recursively to a maximum depth of
three. Any deeper plan is reported as an explicit coverage gap.

The reusable service runner currently covers network create and export,
machine create/start/stop/kill/freeze/unfreeze, port publish/unpublish, image
build/publication, and network-pair reconciliation/removal with canonical
SQLite, managed-file, and dry-runtime oracles. Network and image deletion have
focused ambiguous-catalog-commit cases: once the store confirms that removal
committed, each service completes the already resolved runtime or artifact
cleanup instead of abandoning it.

Machine lifecycle concurrency uses two independently opened state stores to
model separate daemon-child processes. The concurrent-start regression holds
one worker inside the runtime start effect, proves the second worker waits on
the shared machine claim, and then asserts one QEMU start, no compensating
stop, one invalid-state loser, and a running catalog record with the winner's
boot identity. State tests separately prove that claims for different machine
IDs proceed independently.

Pending-launch regressions hold a worker after it has durably saved its QEMU
locator and prove that reconciliation waits for the active machine claim rather
than stopping an in-flight start. A recovery-tagged case injects failure after
the QEMU start effect, abandons the incomplete stopped-machine runtime as a
crashed worker would, and verifies that reconciliation captures the exact
process identity, force-stops the dry QEMU runtime, releases networking, and
clears the incomplete record. A creation-path case combines that post-effect
failure with an unavailable first runtime observation, then verifies that
failed-creation registration cleanup cannot leave the dry QEMU runtime alive
after its machine row is removed.

Generated single-action cases are supplemented by custom cases for mutations
with several possible partial states, concurrency and crash windows,
data-dependent failure branches, filesystem safety failures, and partially
accepted remote protocols. Each custom case states its initial scenario,
trigger, possible partial states, canonical oracle, recovery operation, and
test tier. The maintained design and custom-case template are in
[the mutation recovery TODO](../TODO/mutation-sdk-and-recovery-matrix.md).
QEMU NIC hotplug is one such scripted-protocol case: `device_add` failure must
be followed by `netdev_del`, and the same attachment must then succeed on a
clean retry without retaining a partial backend. Machine-scoped reconciliation
adds structured `query-pci` and QOM netdev observation, owned-TAP observation,
boot-ID rechecks, netdev-only cleanup, and ambiguous-success recovery before
the nested live case proves guest discovery and traffic.

### Process and kernel-bound tests

QEMU, QMP, `qemu-img`, Packer, SSH, host networking, namespaces, WireGuard,
VXLAN, and subprocess capture are tested first through exact command/protocol
construction and injected failures. Disposable namespace tests exercise safe
kernel behavior where possible. Tests must not require a developer's ambient
host network or mutate unrelated host state.

### Live acceptance

Guest boot, DHCP/PXE, SSH/vsock, Kubernetes, Redfish, port publication,
cross-host lab networking, and transferred-image boot require live acceptance.
These flows use the selected user state directory; they never invoke Packer,
QEMU, `qemu-img`, namespace tools, or hypervisor helpers directly to bypass the
CLI.
Live evidence complements unit tests and does not excuse missing tests for
deterministic logic.

The current direct-host L0 functional and L1 host-compatibility harnesses,
base images, cases, requirements, and commands are documented in the
[integration guide](../integration/README.md). L0 is manual/reusable and L1 is
main-push-only. Their result manifests provide supplemental runtime evidence;
clean release-archive installation and lifecycle qualification still require
accepted evidence for the exact release candidate. Historical nested runs below
record earlier qualification, not the current workflow topology or schedule.

Direct runtime process reconciliation was accepted at source revision
`78fab40` by nested-KVM run `direct-runtime-78fab40-20260826-02` on Ubuntu
22.04. Its `release-install` record and cleanup both passed after rebuilding and
verifying the release archives, then exercising daemon restart, abrupt daemon
death and stale-worker pruning, uninstall and reinstall, explicit runtime
teardown, user-manager teardown, and host reboot without automatic VM restart.

## Critical contract map

| Contract | Primary tests | Additional evidence |
| --- | --- | --- |
| State durability and migrations | `internal/state` | CLI restart and live flows |
| Image identity, versions, import, deletion | `internal/imageartifact`, `internal/state`, `internal/cli` | transferred-image live boot |
| Machine specification, creation, lifecycle, and QMP control | `internal/machinespec`, `internal/lifecycle`, `internal/state`, `internal/clients/qemu`, `internal/backend/qemu`, `internal/cli` | rootless QEMU acceptance |
| Network attachment, export, and cleanup | `internal/clients/ip`, `internal/network`, `internal/reconcile`, `internal/cli` | disposable namespaces and live stacks |
| Pair tokens, keys, lifecycle, and cross-host state | `internal/pairing`, `internal/state`, `internal/cli` | two-host guest DHCP acceptance |
| Stack schema and orchestration | `internal/stack`, `internal/cli` | checked-in example acceptance |
| Guest environment and config drives | `internal/guestenv`, `internal/cli` | live cloud-init environment boot |
| Probes, shell, and vsock identity | `internal/probe`, `internal/readiness`, `internal/shell`, `internal/vsock` | live shell and health checks |
| Structured errors and debug artifacts | `internal/diagnostic`, boundary package tests | repository-built CLI error checks |
| Host setup and dependency inspection | `internal/host`, `internal/acceptance` | explicit setup dry runs |
| User daemon, command transport, direct runtime identity, and startup reconciliation | `internal/vmd`, `internal/reconcile`, `internal/clients/qemu`, `internal/clients/ip`, `internal/cli` | repository-built daemon replacement, stale-worker pruning, logout, user-manager teardown, and reboot acceptance |

The Linux AF_VSOCK dial syscall, privileged namespace realization, and actual
hypervisor behavior are intentionally not treated as ordinary unit-test
targets. Their deterministic inputs and failure classification are unit-tested;
their system behavior is accepted live. Packer and QEMU behavior is accepted
through repository-built CLI flows.

## Error tests

User-facing error tests assert the stable classification, summary, ordered
fields, and optional hint. They should use `errors.Is` or `errors.As` to verify
retained causes while ensuring the ordinary rendered message does not expose
raw OS, repository, or subprocess text. Tests may assert an exact complete
message when the CLI contract is intentionally stable; otherwise they should
avoid coupling to irrelevant internal wording.

Every meaningful external boundary should cover the applicable cases:

- missing input or resource;
- permission denial;
- malformed or corrupt data;
- process start, nonzero exit, signal, timeout, and cancellation;
- partial I/O or interrupted mutation;
- rollback and retry;
- concurrent mutation where state ownership can race.

## Coverage review

Write the coverage profile outside tracked source:

```sh
go test -coverprofile=/tmp/vm.cover ./...
go tool cover -func=/tmp/vm.cover
```

Package percentages are diagnostic signals only. Low coverage in a syscall
adapter may be acceptable when its construction and live boundary are covered;
high coverage in a parser does not excuse a missing corruption or rollback
case. The project does not impose a numeric coverage floor.

## Required verification

Normal feature verification is proportional to risk. Before completing a
cross-cutting or persisted-state change, run:

```sh
just check-ci
```

For concurrency-sensitive changes, also run `just test-race` before merge. The
post-merge and release workflows run that suite independently of required CI.

Also check changed text for trailing whitespace and stale local references.
Use Git-based checks only when the current working context explicitly permits
the corresponding Git operation.

Run the smallest relevant live acceptance whenever a change affects external
command construction, privilege boundaries, lifecycle ordering, artifact
compatibility, or guest-visible behavior. Record newly accepted live contracts
in the relevant durable feature document.
