// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

type deadlineFailureConnection struct {
	memoryPowerConnection
	calls   int
	failure error
}

func (c *deadlineFailureConnection) SetDeadline(time.Time) error {
	c.calls++
	if c.calls == 2 {
		return c.failure
	}
	return nil
}

func TestBMCConnectionDiagnostics(t *testing.T) {
	limits := &bmcConnectionLimits{}
	for i := 0; i < 4; i++ {
		release, err := limits.acquire(88)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}
	_, err := limits.acquire(88)
	const want = "BMC connection limit reached\n  guest CID: 88\n  active connections: 4\n  guest connections: 4\n  maximum connections: 64\n  maximum guest connections: 4"
	if err == nil || err.Error() != want {
		t.Fatalf("limit error = %v, want %s", err, want)
	}
	failure := errors.New("deadline failure")
	for _, kind := range []string{"power", "media"} {
		t.Run(kind, func(t *testing.T) {
			request := `{"operation":"state"}`
			if kind == "media" {
				request = `{"version":1,"operation":"list"}` + "\n"
			}
			conn := &deadlineFailureConnection{memoryPowerConnection: memoryPowerConnection{input: bytes.NewReader([]byte(request)), cid: 88}, failure: failure}
			var err error
			want := "BMC power operation deadline could not be set\n  system error: deadline failure"
			if kind == "power" {
				err = (&PowerService{}).handle(t.Context(), conn)
			} else {
				err = (&MediaService{}).handle(t.Context(), conn)
				want = "BMC virtual media transport failed\n  stage: set media operation deadline\n  system error: deadline failure"
			}
			if err == nil || err.Error() != want || !errors.Is(err, failure) {
				t.Fatalf("deadline error = %v, want %s and preserved cause", err, want)
			}
		})
	}
}
