// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package intent is an executable prototype of a per-machine power intent ledger.
package intent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// Open initializes a file-backed ledger. Immediate transactions serialize acceptance,
// dispatch, expiry and completion across independently opened connections.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: absolute, RawQuery: "_txlock=immediate&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	_, err = db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS intent (
 machine TEXT NOT NULL, seq INTEGER NOT NULL, request TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('start','stop','freeze','restart','force-off','force-restart')),
 status TEXT NOT NULL CHECK(status IN ('queued','retry','issued','succeeded','superseded','failed')),
 superseded_by INTEGER, observed_state TEXT, observed_boot TEXT, completed_at TEXT,
 PRIMARY KEY(machine,seq), UNIQUE(machine,request)
);
CREATE UNIQUE INDEX IF NOT EXISTS executing ON intent(machine) WHERE status IN ('issued');
CREATE VIEW IF NOT EXISTS latest_request AS SELECT i.machine,i.seq,i.action,i.status,
 CASE WHEN action IN ('stop','force-off') THEN 'stopped' WHEN action='freeze' THEN 'frozen' ELSE 'running' END AS requested_state
 FROM intent i WHERE i.seq=(SELECT max(j.seq) FROM intent j WHERE j.machine=i.machine);`)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func transaction(ctx context.Context, db *sql.DB, work func(*sql.Tx) error) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if cleanup := tx.Rollback(); cleanup != nil && !errors.Is(cleanup, sql.ErrTxDone) {
			err = errors.Join(err, cleanup)
		}
	}()
	if err = work(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Accept makes request IDs idempotent within a machine. A force entry displaces
// all earlier queued entries. Already issued effects keep their execution slot.
func Accept(ctx context.Context, db *sql.DB, machine, request, action string) (int64, error) {
	if machine == "" || request == "" {
		return 0, errors.New("machine and request ID are required")
	}
	var seq int64
	err := transaction(ctx, db, func(tx *sql.Tx) error {
		var existing string
		err := tx.QueryRowContext(ctx, "SELECT seq,action FROM intent WHERE machine=? AND request=?", machine, request).Scan(&seq, &existing)
		if err == nil {
			if existing != action {
				return fmt.Errorf("request %q already accepted as %q", request, existing)
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO intent(machine,seq,request,action,status)
 SELECT ?,coalesce(max(seq),0)+1,?,?,'queued' FROM intent WHERE machine=? RETURNING seq`, machine, request, action, machine).Scan(&seq)
		if err != nil {
			return err
		}
		if action != "force-off" && action != "force-restart" {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE intent SET superseded_by=?,
 status=CASE WHEN status IN ('queued','retry') THEN 'superseded' ELSE status END
 WHERE machine=? AND seq<? AND status IN ('queued','retry','issued') AND superseded_by IS NULL`, seq, machine, seq)
		return err
	})
	if err != nil {
		return 0, err
	}
	return seq, nil
}

type Observation struct{ State, Boot string }
type Effect struct {
	Sequence int64
	Action   string
}

func satisfied(action string, o Observation) bool {
	switch action {
	case "restart", "force-restart":
		return false
	case "start":
		return o.State == "running"
	case "freeze":
		return o.State == "frozen"
	case "stop", "force-off":
		return o.State == "stopped"
	}
	return false
}

// Advance consumes one fresh observation under the machine execution lock.
// Only the call which commits queued -> issued receives permission to dispatch.
// Worker loss is handled by Recover under the same machine execution lock.
func Advance(ctx context.Context, db *sql.DB, machine string, o Observation) (*Effect, error) {
	if !(o.State == "stopped" && o.Boot == "" || (o.State == "running" || o.State == "frozen") && o.Boot != "") {
		return nil, fmt.Errorf("invalid observation for %q: %+v", machine, o)
	}
	var effect *Effect
	err := transaction(ctx, db, func(tx *sql.Tx) error {
		var seq int64
		var action, status string
		var replaced sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT seq,action,status,superseded_by FROM intent
 WHERE machine=? AND status IN ('queued','retry','issued') ORDER BY seq LIMIT 1`, machine).Scan(&seq, &action, &status, &replaced)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case replaced.Valid || satisfied(action, o):
			outcome := "succeeded"
			if replaced.Valid {
				outcome = "superseded"
			}
			_, err = tx.ExecContext(ctx, `UPDATE intent SET status=?,observed_state=?,observed_boot=?,completed_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE machine=? AND seq=?`, outcome, o.State, o.Boot, machine, seq)
		case status == "issued":
			return nil
		case o.State == "stopped" && action == "freeze":
			_, err = tx.ExecContext(ctx, "UPDATE intent SET status='failed',observed_state=?,observed_boot=? WHERE machine=? AND seq=?", o.State, o.Boot, machine, seq)
		default:
			_, err = tx.ExecContext(ctx, "UPDATE intent SET status='issued' WHERE machine=? AND seq=?", machine, seq)
			effect = &Effect{seq, action}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return effect, nil
}

// Recover returns abandoned work to the scheduler after the previous executor
// has stopped. The caller holds the machine execution lock.
func Recover(ctx context.Context, db *sql.DB, machine string) error {
	_, err := db.ExecContext(ctx, `UPDATE intent SET status=CASE WHEN superseded_by IS NULL THEN 'retry' ELSE 'superseded' END
 WHERE machine=? AND status='issued'`, machine)
	return err
}

// FinishReboot acknowledges the issued sequence after the executor reports success.
// Consumption, the observation and the completion timestamp share one SQLite write.
func FinishReboot(ctx context.Context, db *sql.DB, machine string, seq int64, o Observation) error {
	result, err := db.ExecContext(ctx, `UPDATE intent SET status=CASE WHEN superseded_by IS NULL THEN 'succeeded' ELSE 'superseded' END,
 observed_state=?,observed_boot=?,completed_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
 WHERE machine=? AND seq=? AND status='issued' AND action IN ('restart','force-restart')`, o.State, o.Boot, machine, seq)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("machine %q has no issued reboot at sequence %d", machine, seq)
	}
	return nil
}

// Expire only fails an entry whose effect has never been authorized.
func Expire(ctx context.Context, db *sql.DB, machine string, seq int64) error {
	result, err := db.ExecContext(ctx, "UPDATE intent SET status='failed' WHERE machine=? AND seq=? AND status='queued'", machine, seq)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("machine %q intent %d is no longer queued", machine, seq)
	}
	return nil
}
