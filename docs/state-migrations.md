<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# State database migrations

The internal SQLite database is migrated automatically whenever `vm` opens
state. Migration SQL lives in `internal/state/migrations/`, is embedded in the
binary, and is applied by Goose in ascending numeric order. Goose records each
applied version in `goose_db_version`.

Add one sequentially numbered SQL file for each schema change:

```text
internal/state/migrations/00003_descriptive_name.sql
```

Each file uses Goose `Up` and `Down` annotations. An `Up` migration normally
runs inside one SQLite transaction, preserves accepted existing state, and
populates new canonical tables before readers depend on them. A table rebuild
that must temporarily disable SQLite foreign-key enforcement may use Goose
`NO TRANSACTION`; it must re-enable enforcement, run `foreign_key_check`, and
have upgrade fixtures covering populated dependent tables. Destructive column
or table removal belongs in a later migration after the replacement has been
exercised and verified. Tests must cover both a fresh database and an upgrade
fixture from the preceding accepted version.

The repository predates Goose migration 1. On first open, a database carrying
the former `schema_migrations` version 1 marker is validated, backed up,
baselined, and upgraded. Any other legacy version fails closed. After adoption,
only `goose_db_version` is retained. Databases whose Goose version is newer
than the embedded migrations also fail closed with rollback guidance.

Migrations are an internal storage contract. Users must not run Goose or edit
the migration table directly.

## Automatic migration rollback points

Before an existing recognized database moves to a newer embedded schema, `vm`
holds the state directory's exclusive `state.lock` and uses SQLite's online
backup API to capture one consistent rollback point. The backup includes every
committed transaction visible through the source database, including committed
WAL content; it does not copy `state.db` as an isolated filesystem file.

The backup is created beside the live database with a name of the form:

```text
state.db.pre-migration-v19-to-v20-20260824T120000.000000000Z.db
```

`vm` creates the file with mode `0600` and preserves the invoking user's
ownership when state is opened through `sudo`. Before migration begins, `vm`
checks the copied database's SQLite integrity and source schema version, syncs
the file, publishes it without overwriting another backup, and syncs the state
directory. Any backup, verification, permission, or durability failure stops
the open before Goose applies a migration. An interrupted unpublished copy has
a dot-prefixed `.tmp` name and is not a rollback point.

A fresh database, a database already at the embedded version, and an unknown
future database do not create backups. Published backups are retained; `vm`
never overwrites or prunes them. The operator may remove an old rollback point
after accepting the upgrade and any required downgrade window.

This mechanism protects SQLite schema migration in the same state directory.
It is not a portable or complete lab backup: managed image artifacts, machine
disks, config drives, pairing keys, logs, and runtime files are not copied. A
future migration that also rewrites an owned external artifact must add a
coordinated rollback contract before making that change.

To roll back, first stop the per-user daemon and ensure no `vm` process is using
the state directory. Preserve the upgraded directory, select the rollback point
whose source and target versions match the upgrade, atomically replace
`state.db` with a copy of that file, and remove the upgraded database's
`state.db-wal` and `state.db-shm` before starting the compatible older binary.
Do not restore a backup while the daemon is running, mix it with saved WAL/SHM
files, or use it as a substitute for an operator-managed copy of the entire
state directory when host or artifact recovery is required.

Migration 6 separates mutable image names from immutable image versions and
adds each machine's restrictive backing-version reference. Existing image rows
become version 1 with their UUID retained as an explicit legacy hash. Their
external artifact paths are not silently rebased: starts check that the path
still exists, deletion remains reference-protected, and builds fail closed
while any machine depends on a legacy artifact.

Migration 8 separates content-addressed image artifacts from local name/version
history. Existing version hashes and paths become identity-version-1 artifact
rows without rewriting machine backing references. New builds and imports use
identity version 2, and multiple local versions may reference one artifact.

Migration 12 adds runtime namespace PIDs to managed networks and machine
runtime NICs. It deliberately leaves upgraded values at zero: a legacy machine
PID may represent several networks, so copying it would preserve the shared
namespace coupling. A running legacy machine must be stopped before its network
is realized again; the next consumer then creates the network's isolated
anchor.

Migration 14 removes the original single-NIC columns from machine and runtime
rows after migrations 2 and 12 established the canonical ordered NIC tables.
Normal reads and writes now use only `machine_nics` and
`machine_runtime_nics`; no dual-read or dual-write path remains.

Migration 15 adds machine `max_nic_slots`, stable desired/runtime attachment
identities and slots, QEMU device/netdev locators, runtime attachment phases,
and the runtime topology version. Existing desired and runtime NIC ordinals
become stable slots. Existing machines receive capacity 8 or their larger
current NIC count; running legacy runtimes retain topology version 0 and must
be stopped and started before live attachment.

Migration 16 adds the machine `smbios_product` field. Existing machines receive
an empty product string, preserving their prior QEMU command line. New stack
machines may persist a product identity for guest platform detection.

Migration 17 adds the machine `smbios_serial` field. Existing machines receive
an empty serial, while modeled machines may expose a stable product serial to
guest discovery software.

Migration 18 adds the machine `smbios_manufacturer` field. Existing machines
receive an empty manufacturer, while modeled machines may expose a platform
vendor to guest discovery software.

Migration 20 adds each immutable image artifact's optional parent hash and
QCOW virtual size, expands accepted image identities through version 3, and
indexes parent references. Existing identity-version-1 and identity-version-2
artifacts become roots with an unknown virtual size of zero. The restrictive
self-reference retains a parent artifact until its last child is removed.

Migration 21 adds managed network-link intent. Each row uniquely owns one
managed network, external-interface name, and generated bridge name, with
separate desired and applying/ready operation state for recovery. Existing
networks and exports are unchanged and receive no implicit link.

Migration 23 replaces retired supervisor-unit locators with the PID, procfs
start time, and host boot ID needed to identify a direct runtime process.
Existing runtime rows receive an incomplete zero identity; reconciliation
backfills it only when the process behind the saved PID file is live and can be
observed. The migration does not select, replace, or rewrite a live PID.

Migration 24 adds the effective CPU model to immutable image artifacts and
expands accepted image identities through version 4. Existing artifacts receive
an empty model and retain their version-1, version-2, or version-3 identity and
hash; an empty model continues to select vm's acceleration-specific default.

Migration 32 adds the one-time network-boot reservation to durable machine
restart records. An existing in-progress restart takes ownership of its
machine's pending network-boot flag during migration, and that pending slot is
cleared so later boot-device requests can describe the following boot.

Migration 39 adds the `forward_lldp` network option with a disabled default.
Migration 40 accepts version-5 image identities with nonzero-block content
digests while retaining existing image hashes and references. These migrations
precede the device migrations and retain their published numbers.

Migration 41 adds virtual devices, port identities, and machine bindings.
Migration 42 adds virtual-device deletion phases and durable stack teardown
plans. Existing devices start in `ready` with their IDs, bindings, peer policy,
and artifact locations unchanged. A device enters `deleting` only after a
transaction verifies that it has no machine bindings. Filesystem cleanup must
complete before its catalog owner is removed.

Each stack teardown plan preserves the selected resource IDs and destruction
order across retries and daemon restarts. New child creation is fenced by the
same catalog transactions that save those children. Network runtime snapshots
remain in the plan while catalog-first namespace cleanup is pending, including
after the network row has disappeared. Completing teardown verifies the current
catalog and outstanding runtime cleanup before forgetting its intent. The
migration itself creates no teardown plans and schedules no existing device
for deletion. Finish all pending teardowns before downgrading; older binaries
cannot interpret these recovery records. Stack YAML is unchanged.

Migration 43 adds the device image reference and immutable manifest digest.
Existing source-built devices retain their build paths and receive empty image
fields.

Earlier unmerged device-preview builds used migration numbers 39–41 for these
device changes. Those preview databases do not have the migration history of
released builds. Use the matching preview binary to clean up their resources,
then use a fresh disposable state directory for the updated preview.

Migration 47 adds `machine_hugetlb`, preserving each machine’s optional HugeTLB
memory setting. Existing machines default to ordinary memory backing.

Migration 48 adds `machine_nics.native_device`, defaulting to an empty string.
An empty value retains the existing guest-NIC behavior. A nonempty value names
the native device binding that consumes the managed uplink instead of creating
another guest PCI NIC. Runtime TAP and namespace records continue to use the
existing cleanup lifecycle. Native uplink slots are outside the managed guest
PCI NIC slot range. Stop and remove stacks using native uplinks before downgrading
to a binary that does not understand these bindings.

Migration 49 replaces `machine_restarts`, `machine_media_boot`, and
`machines.pending_boot_once_network` with `machine_boot_settings` and
`machine_boot_intents`. Future selections remain separate from accepted start
and restart reservations. A recoverable legacy launch retains its exact source;
an interrupted launch without trustworthy source or generation evidence retains
an explicit obstruction. Ordinary stopped machines acquire no boot intent.
The migration rejects conflicting legacy selections and cannot be safely
downgraded in place. Use the verified pre-migration backup with a compatible
older binary for rollback. See [boot selection](bmc-media-boot-once.md#storage-migration).

Migration 50 adds shared device parameters. Existing devices receive an empty
parameter map and retain their identity and persistent device files.

Migration 51 separates common media identity from its owner. `media_volumes`
retains the volume ID, hash and target; `bmc_media_volumes` preserves each
existing BMC/target pair and `device_media_volumes` stores native-device
ownership. Composite foreign keys retain target agreement and BMC power-binding
constraints. Deferred subtype foreign keys plus insert, update and delete
triggers enforce exactly one immutable owner per common media record.
Existing media paths, attachments, boot settings and intents are unchanged.

An active file-backed RShim upload from the unmerged schema-50 draft prevents
migration; clean up that draft's resources with its matching CLI first. Such
rows are never silently reclassified as ordinary data. There is no sidecar
reader in the current storage path. Downgrade cannot represent device owners;
restore the verified pre-migration backup with a compatible older binary.

Migration 52 adds `machine_volume_attachments.media_slot`, the target-scoped
slot of each inserted medium, unique per machine and empty for data volumes.
Inserted media take slots in attachment order; a target held at most one
before, so existing media keep slot 0 and their guest serial.

Migration 53 stores per-machine network boot protocol selection.

Migration 54 adds `machine_tpm`, recording which machines have a persistent TPM
2.0. Existing machines default to no TPM. The TPM state itself is a file set in
the machine's storage directory, not a database row.

Migration 55 removes the machine and runtime NIC-capacity columns and adds a
persistent hardware-layout record plus the prepared runtime's PCI map. Clearing
a runtime retains the machine layout. Machines that have never recorded a map
receive one on their next launch; legacy addresses can change on that launch.
Subsequent launches, removals, and additions preserve retained assignments.
The YAML `max_nic_slots` field and CLI `--max-nic-slots` option are removed.

Migrations 56–58 store SSH identities in the `keys` table, associate existing
stacks with their imported identity, and mark the standalone-machine identity
as the default. The database owns private key material after migration; key
files are regenerable caches. See [SSH configuration](project-config.md).

Migration 59 unifies disk attachments and records their controller configuration.

Migration 60 adds checkpoint execution paths and the paused-restore flag to
boot intents. Existing intents retain normal boot behavior. The migration
preserves default and stack SSH identities and tolerates checkpoint fields
already present in the database. It does not renumber or reinterpret the
released PCI and SSH migrations.

Migration 66 adds `machine_memory_merge_disabled`, recording which machines opt
out of QEMU memory merging. Existing machines keep QEMU's default, which allows
merging.

Migration 68 adds the per-machine default boot order and snapshots that default
in accepted boot intents. Existing machines retain the implicit disk policy;
board type and memory-merge settings introduced by earlier migrations are
preserved.

Migration 69 records desired state and the last completed reconcile time.
Machines with a pending boot inherit its running or frozen target. Other
machines inherit their saved lifecycle state. The timestamp stays null until
a reconcile completes.

Migration 70 records the pending force-stop request identity. It carries active
BMC ForceOff requests forward so the daemon can finish them after restarting.
Completing the matching request clears it and records the reconcile timestamp
in the same transaction.

Migration 71 tracks desired and reconciled revisions and the last observed
machine state. Migration 72 records which revision an accepted boot owns so
its completion cannot acknowledge a later request. Pending boots upgraded
from version 71 have no known admission revision; the next reconcile
acknowledges outstanding work after the boot finishes.

Migration 73 clears a conflicting boot intent when a stopped target still has
a matching active BMC ForceOff request. This also repairs databases that
already applied migrations 70 through 72. The force-stop request stays pending
for the daemon to complete.
