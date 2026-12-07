// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package intent

import (
	"database/sql"
	"path/filepath"
	"testing"
)

var running = Observation{"running", "boot-A"}
var stopped = Observation{"stopped", ""}
var frozen = Observation{"frozen", "boot-A"}

func openTest(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}
func accept(t *testing.T, db *sql.DB, id, action string) int64 {
	t.Helper()
	seq, err := Accept(t.Context(), db, "host", id, action)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}
func step(t *testing.T, db *sql.DB, o Observation, seq int64) {
	t.Helper()
	e, err := Advance(t.Context(), db, "host", o)
	if err != nil {
		t.Fatal(err)
	}
	if seq == 0 && e != nil || seq != 0 && (e == nil || e.Sequence != seq) {
		t.Fatalf("observation %+v: effect %+v, want sequence %d", o, e, seq)
	}
}
func status(t *testing.T, db *sql.DB, seq int64, want string) {
	t.Helper()
	var got string
	if err := db.QueryRow("SELECT status FROM intent WHERE machine='host' AND seq=?", seq).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("seq %d status %s, want %s", seq, got, want)
	}
}

func TestFreezeThenForceRestart(t *testing.T) {
	db := openTest(t, filepath.Join(t.TempDir(), "state.db"))
	a := accept(t, db, "a", "freeze")
	step(t, db, running, a)
	skipped := accept(t, db, "b", "stop")
	b := accept(t, db, "c", "force-restart")
	status(t, db, skipped, "superseded")
	step(t, db, frozen, 0)
	status(t, db, a, "superseded")
	var desired string
	var seq int64
	if err := db.QueryRow("SELECT seq,requested_state FROM latest_request WHERE machine='host'").Scan(&seq, &desired); err != nil {
		t.Fatal(err)
	}
	if seq != b || desired != "running" {
		t.Fatalf("late freeze changed latest request to %d %s", seq, desired)
	}
	step(t, db, frozen, b)
	if err := FinishReboot(t.Context(), db, "host", b, Observation{"running", "boot-B"}); err != nil {
		t.Fatal(err)
	}
	status(t, db, b, "succeeded")
	var observed, boot, at string
	if err := db.QueryRow("SELECT observed_state,observed_boot,completed_at FROM intent WHERE seq=? AND machine='host'", b).Scan(&observed, &boot, &at); err != nil {
		t.Fatal(err)
	}
	if observed != "running" || boot != "boot-B" || at == "" {
		t.Fatalf("incomplete completion %q %q %q", observed, boot, at)
	}
}
func TestCrashAroundRestartDispatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db := openTest(t, path)
	reboot := accept(t, db, "r", "restart")
	step(t, db, running, reboot)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path)
	if got := accept(t, db, "r", "restart"); got != reboot {
		t.Fatal("duplicate request allocated new sequence")
	}
	// The first reboot succeeded before the worker died. A later request is pending.
	later := accept(t, db, "later", "stop")
	changed := Observation{"running", "boot-B"}
	if err := Recover(t.Context(), db, "host"); err != nil {
		t.Fatal(err)
	}
	if err := Expire(t.Context(), db, "host", reboot); err == nil {
		t.Fatal("expired an unfinished reboot during recovery")
	}
	step(t, db, changed, reboot)
	if err := FinishReboot(t.Context(), db, "host", reboot, Observation{"running", "boot-C"}); err != nil {
		t.Fatal(err)
	}
	status(t, db, reboot, "succeeded")
	status(t, db, later, "queued")
	if err := Recover(t.Context(), db, "host"); err != nil {
		t.Fatal(err)
	}
	step(t, db, changed, later)

}
func TestExpiredForceOffAndFIFO(t *testing.T) {
	db := openTest(t, filepath.Join(t.TempDir(), "state.db"))
	off := accept(t, db, "off", "force-off")
	if err := Expire(t.Context(), db, "host", off); err != nil {
		t.Fatal(err)
	}
	step(t, db, running, 0)
	status(t, db, off, "failed")
	stop := accept(t, db, "s", "stop")
	start := accept(t, db, "b", "start")
	step(t, db, running, stop)
	step(t, db, stopped, 0)
	status(t, db, stop, "succeeded")
	step(t, db, stopped, start)
	step(t, db, Observation{"running", "boot-C"}, 0)
	status(t, db, start, "succeeded")
}
func TestConcurrentAcceptanceAndDispatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	const n = 8
	type result struct {
		seq    int64
		effect *Effect
		err    error
	}
	results := make(chan result, n)
	conns := make([]*sql.DB, n)
	for i := range conns {
		conns[i] = openTest(t, path)
	}
	for _, db := range conns {
		go func() {
			seq, err := Accept(t.Context(), db, "host", "same", "restart")
			results <- result{seq: seq, err: err}
		}()
	}
	for range n {
		r := <-results
		if r.err != nil || r.seq != 1 {
			t.Fatalf("accept: %+v", r)
		}
	}
	for _, db := range conns {
		go func() { e, err := Advance(t.Context(), db, "host", running); results <- result{effect: e, err: err} }()
	}
	count := 0
	for range n {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.effect != nil {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("authorized %d dispatches", count)
	}
	if _, err := Accept(t.Context(), conns[0], "host", "same", "stop"); err == nil {
		t.Fatal("conflicting reuse of request ID")
	}
}
