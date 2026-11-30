// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// This explorer supplies requests and provider outcomes, not operation scripts.
// Production's stepBoot decides every catalog transition and recovery action.
// IDs are allocated monotonically; crashes preserve catalog and external state.
const bootExplorationBound = 2

type bootProcess struct{ State, Generation string }
type bootTicket struct{ Intent, Generation string }
type bootWorld struct {
	Machine                        domain.Machine
	Process                        bootProcess
	Ticket                         bootTicket
	Intents, Generations, Settings uint8
	Completed, Cancelled, Consumed uint8
	Daemon, Client                 bool
}

type bootProjection struct {
	State                                                     domain.MachineState
	Phase                                                     domain.RuntimePhase
	Generation                                                string
	Identity                                                  domain.ProcessIdentity
	Intent, Original, Reserved, Lifetime, Source, Obstruction string
	Force                                                     bool
	Setting, SettingLifetime, SettingSource                   string
}

func projectBoot(m domain.Machine) bootProjection {
	p := bootProjection{State: m.State}
	if r := m.Runtime; r != nil {
		p.Phase, p.Generation = r.Phase, r.Generation
		p.Identity = domain.ProcessIdentity{PID: r.PID, StartTime: r.ProcessStartTime, HostBootID: r.HostBootID}
	}
	if i := m.BootIntent; i != nil {
		p.Intent, p.Original, p.Reserved, p.Lifetime, p.Source, p.Obstruction = i.ID, i.OriginalGeneration, i.SettingID, i.Lifetime, i.Option.Source, i.Obstruction
		p.Force = i.Force
	}
	if s := m.BootSetting; s != nil {
		p.Setting, p.SettingLifetime, p.SettingSource = s.ID, s.Lifetime, s.Option.Source
	}
	return p
}

type bootWorldKey struct {
	Saved                                                          bootProjection
	Process                                                        bootProcess
	Ticket                                                         bootTicket
	Intents, Generations, Settings, Completed, Cancelled, Consumed uint8
	Daemon, Client                                                 bool
}

func (w bootWorld) key() bootWorldKey {
	return bootWorldKey{projectBoot(w.Machine), w.Process, w.Ticket, w.Intents, w.Generations, w.Settings, w.Completed, w.Cancelled, w.Consumed, w.Daemon, w.Client}
}
func bootID(prefix string, number uint8) string { return fmt.Sprintf("%s%d", prefix, number) }
func bootBit(id string) uint8 {
	switch id {
	case "i1", "s1":
		return 1
	case "i2", "s2":
		return 2
	default:
		return 0
	}
}
func explorerRuntime(generation string, phase domain.RuntimePhase, executing bool) *domain.Runtime {
	r := &domain.Runtime{Generation: generation, Phase: phase, PIDFile: generation + "/qemu.pid", QMPPath: generation + "/qmp", BootID: "boot-" + generation, Accelerator: "auto"}
	if executing {
		r.PID, r.ProcessStartTime, r.HostBootID = 42, 100, "host"
	}
	return r
}
func explorerObservation(process bootProcess) backend.BootObservation {
	observation := backend.BootObservation{State: process.State}
	if process.State != backend.BootAbsent {
		observation.Identity = domain.ProcessIdentity{PID: 42, StartTime: 100, HostBootID: "host"}
	}
	return observation
}

type bootSearchNode struct {
	World  bootWorld
	Parent int
	Edge   string
}

func TestBootCoreExhaustive(t *testing.T) {
	initial := bootWorld{Machine: domain.Machine{ID: "machine", Name: "machine", State: domain.MachineStopped}, Process: bootProcess{State: backend.BootAbsent}, Daemon: true, Client: true}
	queue := []bootSearchNode{{World: initial, Parent: -1, Edge: "initial"}}
	seen := map[bootWorldKey]int{initial.key(): 0}
	adjacency := [][]int{{}}
	attempts, rejected, edges, recovered := 0, 0, 0, 0
	successes := map[bootEventKind]int{}
	path := func(index int, last string) string {
		steps := []string{last}
		for index >= 0 {
			steps = append(steps, queue[index].Edge)
			index = queue[index].Parent
		}
		for i, j := 0, len(steps)-1; i < j; i, j = i+1, j-1 {
			steps[i], steps[j] = steps[j], steps[i]
		}
		return strings.Join(steps, "\n  -> ")
	}
	for cursor := 0; cursor < len(queue); cursor++ {
		if len(queue) > 200000 {
			t.Fatal("exploration exceeded state budget; increase it explicitly rather than truncate coverage")
		}
		before := queue[cursor].World
		add := func(after bootWorld, label string) {
			t.Helper()
			edges++
			if err := checkBootWorld(after); err != nil {
				t.Fatalf("%v\n%s", err, path(cursor, label))
			}
			destination, exists := seen[after.key()]
			if !exists {
				destination = len(queue)
				seen[after.key()] = destination
				queue = append(queue, bootSearchNode{after, cursor, label})
				adjacency = append(adjacency, nil)
			}
			adjacency[cursor] = append(adjacency[cursor], destination+1)
		}
		// Any running process may exit, including while the daemon is unavailable.
		if before.Process.State != backend.BootAbsent {
			after := before
			after.Process = bootProcess{State: backend.BootAbsent}
			add(after, "guest/process exit")
		}
		after := before
		after.Daemon = !before.Daemon
		after.Ticket = bootTicket{}
		add(after, "daemon availability changed; worker observation lost")
		after = before
		after.Client = !before.Client
		add(after, "client availability changed; saved intent unchanged")
		if before.Machine.BootIntent != nil {
			// Every reached pending state must finish under fault-free recovery,
			// without new requests or obstruction. This uses the production selector.
			if err := recoverBootCore(before); err != nil {
				t.Fatalf("fault-free recovery: %v\n%s", err, path(cursor, "recover to completion"))
			}
			recovered++
		}

		if !before.Daemon {
			continue
		}

		step := func(event bootEvent, label string) (bootDecision, bool) {
			t.Helper()
			attempts++
			input := projectBoot(before.Machine)
			decision, err := stepBoot(before.Machine, event)
			if projectBoot(before.Machine) != input {
				t.Fatalf("core mutated its input\n%s", path(cursor, label))
			}
			// Admission is an obligation too: rejecting every request would
			// satisfy safety but is not a valid implementation.
			mustAccept := false
			switch event.Kind {
			case bootAcceptStart:
				mustAccept = before.Machine.BootIntent != nil ||
					(before.Machine.State == domain.MachineStopped && before.Machine.Runtime == nil)
			case bootAcceptRestart:
				running := before.Machine.State == domain.MachineRunning || before.Machine.State == domain.MachineFrozen
				runtime := before.Machine.Runtime
				mustAccept = before.Machine.BootIntent != nil || (running && runtime != nil &&
					(runtime.Phase == domain.RuntimeRunning || event.Force && runtime.Phase == domain.RuntimeCleaning))
			case bootIntentCancelled, bootContinue:
				mustAccept = true
			}
			if mustAccept && err != nil {
				t.Fatalf("valid request was rejected: %v\n%s", err, path(cursor, label))
			}
			if err != nil {
				rejected++
				if diagnostic.Primary(err) == nil {
					t.Fatalf("unclassified rejection: %v", err)
				}
				return bootDecision{}, false
			}
			// These obligations are independent of the reducer's guard helper.
			switch event.Kind {
			case bootRuntimePrepared, bootRuntimeLaunching, bootExecutionGate, bootExecutionCommitted, bootAbsentCleared, bootOriginalStopped, bootIntentJoined:
				if before.Machine.BootIntent == nil || before.Machine.BootIntent.ID != event.IntentID {
					t.Fatalf("stale intent result was accepted\n%s", path(cursor, label))
				}
			}
			switch event.Kind {
			case bootExecutionGate, bootAbsentCleared, bootOriginalStopped, bootCleaning, bootStopped:
				if before.Machine.Runtime == nil || before.Machine.Runtime.Generation != event.Generation {
					t.Fatalf("stale generation result was accepted\n%s", path(cursor, label))
				}
			}
			successes[event.Kind]++
			return decision, true
		}
		persist := func(event bootEvent, label string) {
			t.Helper()
			decision, ok := step(event, label)
			if !ok {
				return
			}
			// A failed write is the existing node. A successful write and a lost
			// acknowledgement have the same durable successor and are explored once.
			next := before
			next.Machine = decision.Machine
			if before.Machine.BootIntent != nil && next.Machine.BootIntent != nil {
				oldIntent, newIntent := *before.Machine.BootIntent, *next.Machine.BootIntent
				if event.Kind == bootIntentJoined {
					if oldIntent.Force && !newIntent.Force {
						t.Fatalf("forced policy downgraded\n%s", path(cursor, label))
					}
					oldIntent.Force = newIntent.Force
					oldIntent.PowerOperationID = newIntent.PowerOperationID
				}
				if !reflect.DeepEqual(oldIntent, newIntent) {
					t.Fatalf("accepted reservation was rewritten\n%s", path(cursor, label))
				}
			}
			if event.Kind == bootIntentCancelled && !reflect.DeepEqual(before.Machine.BootSetting, next.Machine.BootSetting) {
				t.Fatalf("cancellation consumed a selection\n%s", path(cursor, label))
			}
			if event.Kind == bootExecutionCommitted && before.Machine.BootIntent != nil {
				old := before.Machine.BootIntent
				next.Completed |= bootBit(old.ID)
				if before.Machine.BootSetting != nil && before.Machine.BootSetting.ID != old.SettingID &&
					!reflect.DeepEqual(before.Machine.BootSetting, next.Machine.BootSetting) {
					t.Fatalf("completion consumed a newer setting\n%s", path(cursor, label))
				}
				if old.Lifetime == domain.BootOnce && before.Machine.BootSetting != nil && before.Machine.BootSetting.ID == old.SettingID {
					next.Consumed |= bootBit(old.SettingID)
				}
			}
			if event.Kind == bootIntentCancelled && before.Machine.BootIntent != nil {
				next.Cancelled |= bootBit(before.Machine.BootIntent.ID)
			}
			if decision.Action != bootSave && decision.Action != bootDone {
				t.Fatalf("mutation returned effect %v", decision.Action)
			}
			add(next, label)
		}

		if before.Client && before.Intents < bootExplorationBound {
			for _, kind := range []bootEventKind{bootAcceptStart, bootAcceptRestart} {
				for _, force := range []bool{false, true} {
					if kind == bootAcceptStart && force {
						continue
					}
					event := bootEvent{Kind: kind, IntentID: bootID("i", before.Intents+1), ExpectedState: before.Machine.State, ExpectedRuntime: before.Machine.Runtime, Accelerator: "auto", Force: force}
					decision, ok := step(event, fmt.Sprintf("request %v force=%t", kind, force))
					if !ok {
						continue
					}
					next := before
					next.Machine = decision.Machine
					if before.Machine.BootIntent == nil {
						next.Intents++
					}
					add(next, fmt.Sprintf("request %v force=%t", kind, force))
				}
			}
		}
		if before.Client {
			persist(bootEvent{Kind: bootIntentCancelled}, "explicit cancellation/stop")
		}
		if before.Client && before.Settings < bootExplorationBound {
			for _, life := range []string{domain.BootOnce, domain.BootPersistent} {
				for _, source := range []string{domain.BootDisk, domain.BootNetwork} {
					next := before
					next.Settings++
					next.Machine.BootSetting = &domain.BootSetting{ID: bootID("s", next.Settings), Lifetime: life, Option: domain.BootOption{Source: source}}
					add(next, "new boot selection "+life+" "+source)
				}
			}
		}
		// Selector effects are checked independently of reducer mutation rules.
		decision, ok := step(bootEvent{Kind: bootContinue}, "continue/recover")
		if ok && before.Machine.BootIntent == nil && decision.Action != bootDone {
			t.Fatalf("recovery requested a boot without intent\n%s", path(cursor, "continue"))
		}

		if before.Generations < bootExplorationBound {
			for i := uint8(1); i <= before.Intents; i++ {
				event := bootEvent{Kind: bootRuntimePrepared, IntentID: bootID("i", i), ExpectedState: domain.MachineStopped, Runtime: explorerRuntime(bootID("g", before.Generations+1), domain.RuntimePrepared, false)}
				d, ok := step(event, "persist prepared generation")
				if !ok {
					continue
				}
				next := before
				next.Machine = d.Machine
				next.Generations++
				add(next, "persist prepared generation for "+event.IntentID)
			}
		}
		for i := uint8(1); i <= before.Intents; i++ {
			persist(bootEvent{Kind: bootIntentJoined, IntentID: bootID("i", i), Force: true, Operation: "force restart"}, "join/force upgrade "+bootID("i", i))
			for g := uint8(1); g <= before.Generations; g++ {
				intent, generation := bootID("i", i), bootID("g", g)
				persist(bootEvent{Kind: bootRuntimeLaunching, IntentID: intent, ExpectedState: domain.MachineStopped, ExpectedRuntime: explorerRuntime(generation, domain.RuntimePrepared, false)}, "deliver launch save "+intent+"/"+generation)
				event := bootEvent{Kind: bootExecutionGate, IntentID: intent, Generation: generation}
				d, ok := step(event, "execution fence "+intent+"/"+generation)
				matches := before.Machine.BootIntent != nil && before.Machine.BootIntent.ID == intent && before.Machine.Runtime != nil && before.Machine.Runtime.Generation == generation && before.Machine.Runtime.Phase == domain.RuntimeLaunching
				if ok != matches {
					t.Fatalf("execution fence accepted stale authority or rejected current authority\n%s", path(cursor, "execution fence "+intent+"/"+generation))
				}
				if ok && d.Action != bootResume {
					t.Fatal("successful execution fence did not authorize resume")
				}
				if ok && before.Process.State == backend.BootPaused && before.Process.Generation == generation {
					next := before
					next.Process.State = backend.BootExecuting
					add(next, "resume CPUs "+intent+"/"+generation)
				}
			}
		}
		if before.Machine.Runtime != nil {
			runtime := before.Machine.Runtime
			if runtime.Phase == domain.RuntimeLaunching && before.Machine.BootIntent != nil && before.Process.State == backend.BootAbsent {
				next := before
				next.Process = bootProcess{backend.BootPaused, runtime.Generation}
				add(next, "spawn selected QEMU paused")
			}
			// Only the recovery-selected replacement is observed as a pending boot.
			if ok && decision.Action == bootObserve {
				observation := explorerObservation(before.Process)
				observed, valid := step(bootEvent{Kind: bootRuntimeObserved, Observation: observation}, "observe runtime")
				if valid {
					switch observed.Action {
					case bootRelease:
						persist(bootEvent{Kind: bootAbsentCleared, IntentID: before.Machine.BootIntent.ID, Generation: runtime.Generation}, "release confirmed absent generation")
					case bootCommit:
						next := before
						next.Ticket = bootTicket{before.Machine.BootIntent.ID, runtime.Generation}
						add(next, "cache executing observation")
					case bootResume:
						// Gate events above, not an observation alone, authorize CPU execution.
					default:
						t.Fatalf("unexpected observation action %v", observed.Action)
					}
				}
				for _, identity := range []domain.ProcessIdentity{{}, {PID: 43, StartTime: 101, HostBootID: "another-host"}} {
					_, valid := step(bootEvent{Kind: bootRuntimeObserved, Observation: backend.BootObservation{State: backend.BootExecuting, Identity: identity}}, "unavailable or changed process identity")
					saved := domain.ProcessIdentity{PID: runtime.PID, StartTime: runtime.ProcessStartTime, HostBootID: runtime.HostBootID}
					if valid && (!identity.Complete() || (saved.Complete() && saved != identity)) {
						t.Fatal("invalid process identity accepted")
					}
				}
				if _, valid := step(bootEvent{Kind: bootRuntimeObserved, Observation: backend.BootObservation{State: "unknown"}}, "unavailable observation"); valid {
					t.Fatal("unknown execution state accepted")
				}
			}
			// Cleanup can follow an explicit cancellation or original-runtime shutdown.
			original := before.Machine.BootIntent != nil && before.Machine.BootIntent.OriginalGeneration == runtime.Generation && before.Machine.State != domain.MachineStopped
			if before.Machine.BootIntent == nil || original {
				persist(bootEvent{Kind: bootCleaning, ExpectedState: before.Machine.State, Generation: runtime.Generation, Operation: "stop"}, "save cleanup policy")
			}
			if runtime.Phase == domain.RuntimeCleaning {
				if before.Process.State != backend.BootAbsent {
					next := before
					next.Process = bootProcess{State: backend.BootAbsent}
					add(next, "stop selected process")
				} else {
					for g := uint8(1); g <= before.Generations; g++ {
						event := bootEvent{Kind: bootStopped, ExpectedState: before.Machine.State, Generation: bootID("g", g), Operation: "stop"}
						if original {
							event.Kind = bootOriginalStopped
							event.IntentID = before.Machine.BootIntent.ID
						}
						persist(event, "finish cleanup "+event.Generation)
					}
				}
			}
		}
		if before.Ticket.Intent != "" {
			event := bootEvent{Kind: bootExecutionCommitted, IntentID: before.Ticket.Intent, Generation: before.Ticket.Generation,
				ExpectedState: domain.MachineStopped, Runtime: explorerRuntime(before.Ticket.Generation, domain.RuntimeLaunching, true), At: time.Unix(1, 0), Recovered: true}
			matches := before.Machine.BootIntent != nil && before.Machine.BootIntent.ID == event.IntentID && before.Machine.State == domain.MachineStopped && before.Machine.Runtime != nil && before.Machine.Runtime.Generation == event.Generation
			_, valid := step(event, "deliver cached completion")
			if valid != matches {
				t.Fatalf("stale completion accepted or current completion rejected\n%s", path(cursor, "cached completion"))
			}
			if valid {
				persist(event, "commit observed execution "+event.IntentID+"/"+event.Generation)
			}
		}
	}
	for _, kind := range []bootEventKind{bootContinue, bootAcceptStart, bootAcceptRestart, bootRuntimePrepared, bootRuntimeLaunching, bootExecutionGate, bootRuntimeObserved, bootExecutionCommitted, bootAbsentCleared, bootIntentCancelled, bootOriginalStopped, bootCleaning, bootStopped, bootIntentJoined} {
		if successes[kind] == 0 {
			t.Fatalf("event %v never succeeded; explorer coverage is incomplete", kind)
		}
	}
	if destination := os.Getenv("VM_BOOT_CORE_GRAPH"); destination != "" {
		states := make([]bootWorldKey, len(queue))
		for index, node := range queue {
			states[index] = node.World.key()
		}
		data, err := json.Marshal(struct {
			Version int            `json:"version"`
			States  []bootWorldKey `json:"states"`
			Next    [][]int        `json:"next"`
		}{1, states, adjacency})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("exhausted %d reachable states, %d edges, %d core calls (%d rejected); %d pending states recovered without new requests", len(queue), edges, attempts, rejected, recovered)
}

func checkBootWorld(w bootWorld) error {
	m := w.Machine
	if w.Completed&w.Cancelled != 0 {
		return fmt.Errorf("intent both completed and cancelled")
	}
	if m.BootIntent != nil && bootBit(m.BootIntent.ID)&(w.Completed|w.Cancelled) != 0 {
		return fmt.Errorf("resolved intent became active again")
	}
	if m.BootSetting != nil && bootBit(m.BootSetting.ID)&w.Consumed != 0 {
		return fmt.Errorf("consumed selection became current again")
	}
	if m.State != domain.MachineStopped && m.Runtime == nil {
		return fmt.Errorf("live catalog state has no runtime")
	}
	if w.Process.State != backend.BootAbsent && (m.Runtime == nil || m.Runtime.Generation != w.Process.Generation) {
		return fmt.Errorf("external process lost its saved generation")
	}
	return nil
}

// Generic fault-free effect interpreter, run from EVERY reached pending state.
// It uses fresh IDs outside the exploration budget; a test bound must not itself
// prevent recovery. Providers obey exact identity and absence contracts here.
func recoverBootCore(world bootWorld) error {
	machine, process := world.Machine, world.Process
	for turn := 0; turn < 24; turn++ {
		decision, err := stepBoot(machine, bootEvent{Kind: bootContinue})
		if err != nil {
			return err
		}
		if decision.Action == bootDone {
			if machine.BootIntent != nil || machine.State != domain.MachineRunning || machine.Runtime == nil || process.State != backend.BootExecuting {
				return fmt.Errorf("recovery stopped before committing an executing boot")
			}
			return nil
		}
		var event bootEvent
		switch decision.Action {
		case bootShutdown:
			decision, err = stepBoot(machine, bootEvent{Kind: bootCleaning, ExpectedState: machine.State, Generation: machine.Runtime.Generation, Operation: "restart"})
			if err != nil {
				return err
			}
			machine = decision.Machine
			process = bootProcess{State: backend.BootAbsent}
			event = bootEvent{Kind: bootOriginalStopped, IntentID: machine.BootIntent.ID, Generation: machine.Runtime.Generation}
		case bootPrepare:
			event = bootEvent{Kind: bootRuntimePrepared, IntentID: machine.BootIntent.ID, ExpectedState: domain.MachineStopped, Runtime: explorerRuntime("recovery-generation", domain.RuntimePrepared, false)}
			decision, err = stepBoot(machine, event)
			if err != nil {
				return err
			}
			machine = decision.Machine
			event = bootEvent{Kind: bootRuntimeLaunching, IntentID: machine.BootIntent.ID, ExpectedState: domain.MachineStopped, ExpectedRuntime: machine.Runtime}
			decision, err = stepBoot(machine, event)
			if err != nil {
				return err
			}
			machine = decision.Machine
			process = bootProcess{backend.BootPaused, machine.Runtime.Generation}
			event = bootEvent{Kind: bootExecutionGate, IntentID: machine.BootIntent.ID, Generation: machine.Runtime.Generation}
			if _, err = stepBoot(machine, event); err != nil {
				return err
			}
			process.State = backend.BootExecuting
			continue
		case bootObserve:
			decision, err = stepBoot(machine, bootEvent{Kind: bootRuntimeObserved, Observation: explorerObservation(process)})
			if err != nil {
				return err
			}
			switch decision.Action {
			case bootRelease:
				event = bootEvent{Kind: bootAbsentCleared, IntentID: machine.BootIntent.ID, Generation: machine.Runtime.Generation}
			case bootResume:
				if _, err = stepBoot(machine, bootEvent{Kind: bootExecutionGate, IntentID: machine.BootIntent.ID, Generation: machine.Runtime.Generation}); err != nil {
					return err
				}
				process.State = backend.BootExecuting
				continue
			case bootCommit:
				event = bootEvent{Kind: bootExecutionCommitted, IntentID: machine.BootIntent.ID, Generation: machine.Runtime.Generation, ExpectedState: domain.MachineStopped, Runtime: decision.Machine.Runtime, At: time.Unix(1, 0), Recovered: true}
			default:
				return fmt.Errorf("unexpected observed action %v", decision.Action)
			}
		default:
			return fmt.Errorf("unexpected recovery action %v", decision.Action)
		}
		decision, err = stepBoot(machine, event)
		if err != nil {
			return err
		}
		machine = decision.Machine
	}
	return fmt.Errorf("recovery failed to reach completion within 24 core turns")
}
