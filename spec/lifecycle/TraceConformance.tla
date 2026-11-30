-------------------------- MODULE TraceConformance --------------------------
\* SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
\* SPDX-License-Identifier: MIT
EXTENDS MachineLifecycle, Sequences
CONSTANT Observations
VARIABLE cursor
traceVars == <<s, cursor>>

\* Projection contains only recorded fields. History, counters, and cached
\* execution tickets are model witnesses, never manufactured Go observations.
View == [state |-> s.state, phase |-> s.phase,
         generation |-> IF s.phase = "none" THEN 0 ELSE s.generation,
         process |-> s.process, intent |-> s.intent, original |-> s.original,
         setting |-> s.setting, reserved |-> s.reserved,
         blocked |-> s.blocked, daemon |-> s.daemon, client |-> s.client]

TraceInit == Init /\ cursor = 1 /\ View = Observations[1]

\* Go's dry QEMU client exposes absent -> executing as one action. Only the
\* model's intervening paused process is permitted between those samples.
PausedLaunchBridge ==
    /\ View.process = "absent" /\ View.phase = "launching"
    /\ Observations[cursor + 1].process = "executing"
    /\ View' = [Observations[cursor + 1] EXCEPT !.process = "paused"]

\* Running-runtime recovery folds ReapExited and FinishCleanup into a single
\* saved-state update. Permit precisely that intermediate cleaning phase.
ExitedCleanupBridge ==
    /\ View.phase = "running" /\ View.process = "absent" /\ View.intent = 0
    /\ Observations[cursor + 1] = [View EXCEPT !.state = "stopped",
                                            !.phase = "none", !.generation = 0]
    /\ View' = [View EXCEPT !.phase = "cleaning"]

FollowModel ==
    /\ cursor < Len(Observations)
    /\ Next
    /\ \/ View' = View
       \/ View' = Observations[cursor + 1]
       \/ PausedLaunchBridge
       \/ ExitedCleanupBridge
    /\ UNCHANGED cursor

AdvanceObservation ==
    /\ cursor < Len(Observations)
    /\ View = Observations[cursor + 1]
    /\ cursor' = cursor + 1
    /\ UNCHANGED s

TraceSpec == TraceInit /\ [][FollowModel \/ AdvanceObservation]_traceVars

\* Reachability query: a violation is a witness matching the ENTIRE trace.
\* Successful exhaustive checking means no matching execution exists.
TraceNotReached == cursor < Len(Observations)
=============================================================================
