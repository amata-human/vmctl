-------------------------- MODULE MachineLifecycle --------------------------
\* SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
\* SPDX-License-Identifier: MIT
EXTENDS Naturals, FiniteSets

CONSTANTS MaxIntent, MaxGeneration, MaxSetting
ASSUME /\ MaxIntent > 0 /\ MaxGeneration > 0 /\ MaxSetting > 0

\* One machine. Zero means no identity; positive identities are never reused.
\* s contains saved state, external reality, and explicitly identified ghosts.
VARIABLE s
vars == <<s>>

Init == s = [state |-> "stopped", phase |-> "none", generation |-> 0,
             process |-> "absent", intent |-> 0, original |-> 0,
             setting |-> 0, reserved |-> 0, blocked |-> FALSE,
             nextIntent |-> 1, nextSetting |-> 1,
             daemon |-> TRUE, client |-> TRUE,
             ticketIntent |-> 0, ticketGeneration |-> 0,
             completed |-> {}, cancelled |-> {}, consumed |-> {}]

Active == s.intent # 0
CanControl == s.daemon
TicketMatches == /\ Active /\ s.ticketIntent = s.intent
                 /\ s.ticketGeneration = s.generation

SetBootOnce ==
    /\ CanControl /\ s.nextSetting <= MaxSetting
    /\ s' = [s EXCEPT !.setting = s.nextSetting,
                     !.nextSetting = @ + 1]

AcceptStart ==
    /\ CanControl /\ ~Active /\ s.nextIntent <= MaxIntent
    /\ s.state = "stopped" /\ s.phase = "none"
    /\ s' = [s EXCEPT !.intent = s.nextIntent, !.nextIntent = @ + 1,
                     !.reserved = s.setting, !.original = 0, !.blocked = FALSE]

AcceptRestart ==
    /\ CanControl /\ ~Active /\ s.nextIntent <= MaxIntent
    /\ s.state \in {"running", "frozen"} /\ s.phase = "running"
    /\ s' = [s EXCEPT !.intent = s.nextIntent, !.nextIntent = @ + 1,
                     !.reserved = s.setting, !.original = s.generation,
                     !.blocked = FALSE]

\* Abstract admission boundary: cancellation and entry into cleanup are folded
\* together. Actual Go uses multiple steps under the per-machine claim.
AcceptStop ==
    /\ CanControl /\ (Active \/ s.phase # "none")
    /\ s' = [s EXCEPT !.cancelled = IF Active THEN @ \cup {s.intent} ELSE @,
                     !.intent = 0, !.reserved = 0, !.original = 0,
                     !.blocked = FALSE,
                     !.phase = IF s.phase = "none" THEN "none" ELSE "cleaning"]

BeginRestartShutdown ==
    /\ CanControl /\ Active /\ s.original = s.generation
    /\ s.phase = "running"
    /\ s' = [s EXCEPT !.phase = "cleaning"]

StopProcess ==
    /\ CanControl /\ s.phase = "cleaning" /\ s.process # "absent"
    /\ s' = [s EXCEPT !.process = "absent"]

FinishCleanup ==
    /\ CanControl /\ s.phase = "cleaning" /\ s.process = "absent"
    /\ s' = [s EXCEPT !.state = "stopped", !.phase = "none"]

Prepare ==
    /\ CanControl /\ Active /\ ~s.blocked
    /\ s.state = "stopped" /\ s.phase = "none"
    /\ s.generation < MaxGeneration
    /\ s' = [s EXCEPT !.generation = @ + 1, !.phase = "prepared"]

MarkLaunching ==
    /\ CanControl /\ Active /\ ~s.blocked /\ s.phase = "prepared"
    /\ s' = [s EXCEPT !.phase = "launching"]

SpawnPaused ==
    /\ CanControl /\ Active /\ ~s.blocked
    /\ s.phase = "launching" /\ s.process = "absent"
    /\ s' = [s EXCEPT !.process = "paused"]

\* A saved observation may survive later changes. It confers no authority.
CaptureTicket ==
    /\ CanControl /\ Active /\ s.phase = "launching"
    /\ ~TicketMatches
    /\ s' = [s EXCEPT !.ticketIntent = s.intent,
                     !.ticketGeneration = s.generation]

ResumeExecution ==
    /\ CanControl /\ TicketMatches /\ ~s.blocked
    /\ s.phase = "launching" /\ s.process = "paused"
    /\ s' = [s EXCEPT !.process = "executing"]

\* Atomic SQLite boundary: publish running state, consume only the matching
\* one-shot selection, clear intent, and complete the owning operation.
CommitExecution ==
    /\ CanControl /\ TicketMatches
    /\ s.phase = "launching" /\ s.process = "executing"
    /\ s' = [s EXCEPT !.state = "running", !.phase = "running",
                     !.completed = @ \cup {s.intent},
                     !.consumed = IF s.setting # 0 /\ s.setting = s.reserved
                                  THEN @ \cup {s.setting} ELSE @,
                     !.setting = IF s.setting = s.reserved THEN 0 ELSE @,
                     !.intent = 0, !.reserved = 0, !.original = 0,
                     !.blocked = FALSE]

\* Confirmed absence permits retry; an unavailable observation does not.
RetryAbsent ==
    /\ CanControl /\ Active /\ s.phase \in {"prepared", "launching"}
    /\ s.process = "absent"
    /\ s' = [s EXCEPT !.phase = "none"]

ObserveObstruction ==
    /\ CanControl /\ Active /\ ~s.blocked
    /\ s.phase \in {"none", "prepared", "launching"}
    /\ s.process # "executing"
    /\ s' = [s EXCEPT !.blocked = TRUE]

\* Obstruction resolution is environmental, not automatic cancellation.
ResolveObstruction ==
    /\ CanControl /\ Active /\ s.blocked
    /\ s' = [s EXCEPT !.blocked = FALSE]

Freeze ==
    /\ CanControl /\ ~Active /\ s.phase = "running"
    /\ s.state = "running" /\ s.process = "executing"
    /\ s' = [s EXCEPT !.state = "frozen", !.process = "paused"]

Unfreeze ==
    /\ CanControl /\ ~Active /\ s.phase = "running"
    /\ s.state = "frozen" /\ s.process = "paused"
    /\ s' = [s EXCEPT !.state = "running", !.process = "executing"]

GuestExit ==
    /\ s.process # "absent"
    /\ s' = [s EXCEPT !.process = "absent"]

ReapExited ==
    /\ CanControl /\ ~Active /\ s.phase = "running"
    /\ s.process = "absent"
    /\ s' = [s EXCEPT !.phase = "cleaning"]

\* Daemon exit does not terminate detached QEMU or erase SQLite intent.
Crash == /\ s.daemon /\ s' = [s EXCEPT !.daemon = FALSE,
                                      !.ticketIntent = 0, !.ticketGeneration = 0]
RecoverDaemon == /\ ~s.daemon /\ s' = [s EXCEPT !.daemon = TRUE]
Disconnect == /\ s.client /\ s' = [s EXCEPT !.client = FALSE]
Reconnect == /\ ~s.client /\ s' = [s EXCEPT !.client = TRUE]

Next == \/ SetBootOnce \/ AcceptStart \/ AcceptRestart \/ AcceptStop
        \/ BeginRestartShutdown \/ StopProcess \/ FinishCleanup
        \/ Prepare \/ MarkLaunching \/ SpawnPaused \/ CaptureTicket
        \/ ResumeExecution \/ CommitExecution \/ RetryAbsent
        \/ ObserveObstruction \/ ResolveObstruction
        \/ Freeze \/ Unfreeze \/ GuestExit \/ ReapExited
        \/ Crash \/ RecoverDaemon \/ Disconnect \/ Reconnect

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ s.state \in {"stopped", "running", "frozen"}
    /\ s.phase \in {"none", "prepared", "launching", "running", "cleaning"}
    /\ s.process \in {"absent", "paused", "executing"}
    /\ s.generation \in 0..MaxGeneration
    /\ s.original \in 0..MaxGeneration
    /\ s.intent \in 0..MaxIntent /\ s.ticketIntent \in 0..MaxIntent
    /\ s.ticketGeneration \in 0..MaxGeneration
    /\ s.setting \in 0..MaxSetting /\ s.reserved \in 0..MaxSetting
    /\ s.nextIntent \in 1..(MaxIntent + 1)
    /\ s.nextSetting \in 1..(MaxSetting + 1)
    /\ s.completed \subseteq 1..MaxIntent
    /\ s.cancelled \subseteq 1..MaxIntent
    /\ s.consumed \subseteq 1..MaxSetting
    /\ s.daemon \in BOOLEAN /\ s.client \in BOOLEAN /\ s.blocked \in BOOLEAN

ResolvedIntentIsInactive == s.intent \notin (s.completed \cup s.cancelled)
CompletionExcludesCancellation == s.completed \cap s.cancelled = {}
NoRuntimeWithoutGeneration == s.phase # "none" => s.generation > 0
NoProcessWithoutRuntime == s.process # "absent" => s.phase # "none"
PendingLaunchNeedsIntent == s.phase \in {"prepared", "launching"} => Active
ConsumedSelectionIsCleared == s.setting \notin s.consumed
RunningCatalogHasRuntime == s.state \in {"running", "frozen"} =>
                           s.phase \in {"running", "cleaning"}

\* Temporal safety properties examine transitions, not just individual states.
DisconnectPreservesIntent == [][((s.client /\ ~s'.client) =>
                                s'.intent = s.intent)]_vars
NewerSelectionSurvives == [][((s.completed' # s.completed /\
                             s.setting # s.reserved) => s'.setting = s.setting)]_vars
NoReplayAfterCompletion == [][((s.process = "absent" /\ s'.process = "paused") =>
                             (Active /\ s.intent \notin s.completed /\
                              s.intent \notin s.cancelled))]_vars
FencedExecution == [][((s.phase = "launching" /\ s.process = "paused" /\
                         s'.process = "executing") => TicketMatches)]_vars
FencedCompletion == [][(s.completed' # s.completed => TicketMatches)]_vars
=============================================================================
