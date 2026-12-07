<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Proposed force-request reconciliation

Accepting `vm kill`, BMC `ForceOff`, or BMC `ForceRestart` should immediately
schedule reconciliation of the target machine. The periodic sweep provides
recovery after interruption. It should never be required for ordinary dispatch.

1. In one transaction, record the new intent and mark the machine as needing
   reconciliation. Kill and ForceOff request stopped. ForceRestart requests
   running and records a reboot intent with its own identity. Replaying an
   accepted BMC operation reuses its identity.
2. After commit, wake the target's reconciler before reporting acceptance. An
   idle target can run immediately. If a worker already owns the target, it
   must see the new intent at its next action boundary. Keep at most one
   worker performing machine effects for that target.
3. Wake a graceful guest-exit observation immediately. Allow an in-flight QMP
   command to return or reach its deadline.
   Save its observed outcome. Before choosing the next action, read the latest
   intent. In particular, if graceful shutdown finishes after a kill was
   accepted, leave the machine stopped.
4. Acknowledge a reconcile and advance its completion timestamp together,
   conditional on the intent identity still matching. If another request
   won the race, retain the pending work and continue immediately. Partial
   progress may be committed separately.
5. Recover committed pending work after daemon restart, including a crash
   between commit and wake. A BMC acknowledgement means the request was
   durably accepted. The power-operation query reports the physical outcome.

## Acceptance tests

- Hold a graceful restart inside its shutdown action. Submit kill or ForceOff
  and verify that acceptance and the stopped desired state are observable
  before releasing the QMP response. Hold the guest running and verify the
  worker sends a force-stop before the graceful deadline, without starting a
  replacement.
- Submit ForceRestart while an earlier action holds the claim. Verify that the
  new restart identity survives the old action's completion and produces the
  requested running generation exactly once.
- Submit a force request with the periodic sweep disabled and the worker idle.
  Verify that it begins reconciliation. Repeat with the request committed
  during the worker's final acknowledgement and verify that no wake is lost.
- Restart the daemon after commit but before wake. Verify that it recovers the
  pending request. Retry the same BMC operation and verify that it cannot
  trigger a second reboot.
