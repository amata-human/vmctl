// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package native

import (
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

type manualTestSubscription struct{ changes chan struct{} }

func (s *manualTestSubscription) Changes() <-chan struct{} { return s.changes }
func (s *manualTestSubscription) Close()                   {}
func TestManualPeerEventsAvoidSubscriptionButPreserveExplicitWake(t *testing.T) {
	for _, manual := range []bool{false, true} {
		calls := 0
		runs := 0
		scheduled := make(chan struct{}, 1)
		n := &eventNotifier{signal: func() { scheduled <- struct{}{} }}
		s := &Setup{notifier: n}
		if _, err := s.OnEvent(func() error { runs++; return nil }); err != nil {
			t.Fatal(err)
		}
		if manual {
			if err := s.ManualPeerEvents(); err != nil {
				t.Fatal(err)
			}
		}
		m := &attachedModel{Setup: s}
		i := &deviceInstance{Instance: &devicecore.Instance{Model: m}, notifier: n}
		i.startPeerEvents(func() device.PeerSubscription {
			calls++
			sub := &manualTestSubscription{make(chan struct{}, 1)}
			sub.changes <- struct{}{}
			return sub
		})
		if manual {
			if calls != 0 || i.eventDone != nil {
				t.Fatal("manual model still subscribed")
			}
			n.Notify()
		} else if calls != 1 {
			t.Fatal("default automatic subscription lost")
		}
		awaitEvent(t, scheduled)
		if err := i.HandleEvents(); err != nil {
			t.Fatal(err)
		}
		if runs != 1 {
			t.Fatal("explicit/automatic notification failed")
		}
		if i.eventStop != nil {
			close(i.eventStop)
			<-i.eventDone
		}
	}
}
func TestManualPeerEventsValidation(t *testing.T) {
	s := &Setup{}
	if err := s.ManualPeerEvents(); err == nil || err.Error() != "manual peer events require an event handler" {
		t.Fatalf("missing handler: %v", err)
	}
	s.sealed = true
	if err := s.ManualPeerEvents(); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("sealed setup: %v", err)
	}
}
