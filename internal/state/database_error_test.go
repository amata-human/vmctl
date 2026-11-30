// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type codedDatabaseError struct {
	code    int
	message string
}

func (e codedDatabaseError) Error() string { return e.message }
func (e codedDatabaseError) Code() int     { return e.code }

func TestStateReadErrorUsesTypedDecodeClassification(t *testing.T) {
	raw := errors.New("invalid connection")
	unavailable := stateReadError("list machines", raw)
	if !diagnostic.IsCode(unavailable, diagnostic.CodeUnavailable) || diagnostic.IsCode(unavailable, diagnostic.CodeCorrupt) {
		t.Fatalf("untyped error classification = %v", unavailable)
	}

	decodeCause := errors.New("bad timestamp")
	corrupt := stateReadError("list machines", stateDecodeError(decodeCause))
	if !diagnostic.IsCode(corrupt, diagnostic.CodeCorrupt) || !errors.Is(corrupt, decodeCause) {
		t.Fatalf("decode error classification = %v", corrupt)
	}
	if got, want := corrupt.Error(), "saved state is invalid\n  invalid field: database row\n  hint: restore the state database from a valid backup"; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestStateUpdateErrorRendersUnclassifiedDatabaseCause(t *testing.T) {
	cause := errors.New("SQL logic error: no such column: missing (1)")
	err := stateUpdateError("apply transaction", cause)
	want := "saved state cannot be updated\n" +
		"  operation: apply transaction\n" +
		"  reason: database is unavailable\n" +
		"  system error: SQL logic error: no such column: missing (1)"
	if got := err.Error(); got != want {
		t.Fatalf("stateUpdateError() = %q, want %q", got, want)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("stateUpdateError() = %v, want wrapped cause", err)
	}
}

func TestStateUpdateErrorIdentifiesForeignKeyFailure(t *testing.T) {
	cause := codedDatabaseError{code: 787, message: "constraint failed: FOREIGN KEY constraint failed (787)"}
	wrapped := fmt.Errorf("update machine %q: %w", "node", cause)
	err := stateUpdateError("apply transaction", wrapped)
	want := "saved state cannot be updated\n" +
		"  operation: apply transaction\n" +
		"  reason: foreign key constraint failed\n" +
		"  system error: update machine \"node\": constraint failed: FOREIGN KEY constraint failed (787)"
	if got := err.Error(); got != want {
		t.Fatalf("stateUpdateError() = %q, want %q", got, want)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("stateUpdateError() = %v, want wrapped cause", err)
	}
}

func TestReadRollbackErrorRetainsPrimaryAndRollbackFailures(t *testing.T) {
	primary := errors.New("read failed")
	rollback := errors.New("rollback failed")
	err := readRollbackError(primary, rollback)
	if !errors.Is(err, primary) || !errors.Is(err, rollback) {
		t.Fatalf("readRollbackError() = %v, want both causes", err)
	}
	if got, want := err.Error(), primary.Error(); got != want {
		t.Fatalf("readRollbackError() = %q, want primary %q", got, want)
	}
}

func TestReadWithCorruptionRecoveryReopensOnce(t *testing.T) {
	corrupt := codedDatabaseError{code: 11, message: "database disk image is malformed"}
	reads, resets := 0, 0
	result, err := readWithCorruptionRecovery("/state/state.db", func() (string, error) {
		reads++
		if reads == 1 {
			return "", corrupt
		}
		return "recovered", nil
	}, func() error {
		resets++
		return nil
	})
	if err != nil || result != "recovered" {
		t.Fatalf("readWithCorruptionRecovery() = %q, %v", result, err)
	}
	if reads != 2 || resets != 1 {
		t.Fatalf("recovery attempts = reads %d, resets %d; want 2, 1", reads, resets)
	}
}

func TestReadWithCorruptionRecoveryReportsPersistentFailure(t *testing.T) {
	corrupt := codedDatabaseError{code: 11, message: "database disk image is malformed"}
	reads, resets := 0, 0
	_, err := readWithCorruptionRecovery("/state/state.db", func() (string, error) {
		reads++
		return "", corrupt
	}, func() error {
		resets++
		return nil
	})
	want := "saved state is corrupt\n" +
		"  operation: read records\n" +
		"  state database: /state/state.db\n" +
		"  hint: stop vm operations, preserve the database, and restore a verified backup before retrying"
	if err == nil || err.Error() != want {
		t.Fatalf("readWithCorruptionRecovery() error = %q, want %q", err, want)
	}
	if !diagnostic.IsCode(err, diagnostic.CodeCorrupt) || !errors.Is(err, corrupt) {
		t.Fatalf("readWithCorruptionRecovery() classification = %v", err)
	}
	if reads != 2 || resets != 1 {
		t.Fatalf("recovery attempts = reads %d, resets %d; want 2, 1", reads, resets)
	}
}

func TestReadWithCorruptionRecoveryDoesNotRetryOtherFailures(t *testing.T) {
	cause := errors.New("database is busy")
	reads, resets := 0, 0
	_, err := readWithCorruptionRecovery("/state/state.db", func() (string, error) {
		reads++
		return "", cause
	}, func() error {
		resets++
		return nil
	})
	if !errors.Is(err, cause) || reads != 1 || resets != 0 {
		t.Fatalf("ordinary failure = %v, reads %d, resets %d; want cause, 1, 0", err, reads, resets)
	}
}

func TestDatabaseForAccessReplacesStaleHandle(t *testing.T) {
	current := &sql.DB{}
	store := &Store{db: current}
	selected, err := store.databaseForAccess(t.Context(), &sql.DB{})
	if err != nil {
		t.Fatal(err)
	}
	if selected != current {
		t.Fatalf("databaseForAccess() = %p, want current handle %p", selected, current)
	}
}

func TestCorruptWriteIsNotRetried(t *testing.T) {
	store := MustNew(t.TempDir())
	corrupt := codedDatabaseError{code: 11, message: "database disk image is malformed"}
	attempts := 0
	err := store.write(t.Context(), "test corrupt write", func(*sql.Conn) error {
		attempts++
		return corrupt
	})
	if attempts != 1 {
		t.Fatalf("write attempts = %d, want 1", attempts)
	}
	if !errors.Is(err, corrupt) {
		t.Fatalf("write error = %v, want wrapped corruption", err)
	}
}
