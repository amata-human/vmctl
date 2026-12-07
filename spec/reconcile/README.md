<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Reconcile engine contract

Independent machines can reconcile concurrently. A snapshot read returns
committed desired state, the last observed state, and the last completed
reconcile time. Reading a snapshot does not request reconciliation.

A boot reservation owns the desired revision assigned when the reservation was
accepted or replaced. When the replacement runtime is executing, one transaction
records its observed state, the completion time, the reservation's acknowledged
revision, and the associated power operation's success. A later request stays
pending. For a reservation carried over from schema 71, the admission revision
is unknown. Boot completion records the observation and leaves the revision
for a subsequent reconcile.

Individual lifecycle steps can commit before completion. After interruption,
recovery reads the durable reservation and inspects the runtime. A successful
effect whose completion was lost may be retried. An older freeze or unfreeze
can record its physical result while a newer request owns the desired state.
When a pause is accepted after a restart reservation, recovery pauses the
replacement runtime before acknowledging the pause revision. A failed pause
remains pending across retries and daemon restarts.

The ordered per-machine intent ledger in `intent/` is an executable prototype.
Its tests cover FIFO execution, explicit force supersession, concurrent
acceptance, and recovery of an unacknowledged reboot:

```sh
go test -race ./spec/reconcile/intent
```
