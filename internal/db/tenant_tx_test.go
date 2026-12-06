package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeBeginner struct {
	tx      *fakeTx
	lastOpt pgx.TxOptions
	beginFn func(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
	called  bool
}

func (f *fakeBeginner) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	f.called = true
	f.lastOpt = opts
	if f.beginFn != nil {
		return f.beginFn(ctx, opts)
	}
	return f.tx, nil
}

type execCall struct {
	sql  string
	args []any
}

type fakeTx struct {
	pgx.Tx // embed interface for unused methods

	execCalls  []execCall
	execErr    error
	commitErr  error
	committed  bool
	rolledBack bool
}

func (f *fakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.execCalls = append(f.execCalls, execCall{sql: sql, args: args})
	if f.execErr != nil {
		return pgconn.CommandTag{}, f.execErr
	}
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (f *fakeTx) Commit(_ context.Context) error {
	if f.commitErr != nil {
		return f.commitErr
	}
	f.committed = true
	return nil
}

func (f *fakeTx) Rollback(_ context.Context) error {
	f.rolledBack = true
	return nil
}

func TestWithTenantTx_Success(t *testing.T) {
	const rawTenantID = "  550E8400-E29B-41D4-A716-446655440000  "
	const expectedTenantID = "550e8400-e29b-41d4-a716-446655440000"

	tx := &fakeTx{}
	beginner := &fakeBeginner{tx: tx}

	fnCalled := false
	err := WithTenantTx(context.Background(), beginner, rawTenantID, func(_ context.Context, gotTx pgx.Tx) error {
		fnCalled = true
		if gotTx != tx {
			t.Fatalf("expected fake tx to be passed to callback")
		}
		if len(tx.execCalls) != 1 {
			t.Fatalf("expected set_config to run before callback, got %d exec calls", len(tx.execCalls))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !fnCalled {
		t.Fatalf("expected callback to be invoked")
	}
	if !tx.committed {
		t.Fatalf("expected transaction to be committed")
	}
	if tx.rolledBack {
		t.Fatalf("expected transaction not to be rolled back on success")
	}

	call := tx.execCalls[0]
	if call.sql != setLocalTenantSQL {
		t.Fatalf("unexpected SQL: got %q, want %q", call.sql, setLocalTenantSQL)
	}
	if len(call.args) != 1 || call.args[0] != expectedTenantID {
		t.Fatalf("unexpected args: got %v, want [%s]", call.args, expectedTenantID)
	}
}

func TestWithTenantTx_RejectsInvalidTenantID(t *testing.T) {
	invalidIDs := []string{
		"",
		"   ",
		"not-a-uuid",
		"00000000-0000-0000-0000-000000000000",
		"550e8400-e29b-41d4-a716-44665544000g",
		"550e8400e29b41d4a716446655440000",
	}

	for _, id := range invalidIDs {
		beginner := &fakeBeginner{tx: &fakeTx{}}
		err := WithTenantTx(context.Background(), beginner, id, func(_ context.Context, _ pgx.Tx) error {
			t.Fatalf("callback should not run for invalid tenant id %q", id)
			return nil
		})
		if !errors.Is(err, ErrInvalidTenantID) {
			t.Fatalf("for %q: expected ErrInvalidTenantID, got %v", id, err)
		}
		if beginner.called {
			t.Fatalf("for %q: BeginTx must not be called for invalid tenant id", id)
		}
	}
}

func TestWithTenantTx_RollsBackOnCallbackError(t *testing.T) {
	tx := &fakeTx{}
	beginner := &fakeBeginner{tx: tx}
	sentinel := errors.New("business failure")

	err := WithTenantTx(context.Background(), beginner, "550e8400-e29b-41d4-a716-446655440000", func(_ context.Context, _ pgx.Tx) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	if tx.committed {
		t.Fatalf("expected transaction not to be committed")
	}
	if !tx.rolledBack {
		t.Fatalf("expected transaction to be rolled back")
	}
}

func TestWithTenantTx_RollsBackOnSetConfigError(t *testing.T) {
	setErr := errors.New("pg error")
	tx := &fakeTx{execErr: setErr}
	beginner := &fakeBeginner{tx: tx}

	err := WithTenantTx(context.Background(), beginner, "550e8400-e29b-41d4-a716-446655440000", func(_ context.Context, _ pgx.Tx) error {
		t.Fatalf("callback must not run when set_config fails")
		return nil
	})
	if !errors.Is(err, setErr) {
		t.Fatalf("expected wrapped setErr, got %v", err)
	}
	if !tx.rolledBack {
		t.Fatalf("expected transaction to be rolled back")
	}
}

func TestWithTenantTx_RollsBackOnPanic(t *testing.T) {
	tx := &fakeTx{}
	beginner := &fakeBeginner{tx: tx}

	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic to propagate")
		}
		if !tx.rolledBack {
			t.Fatalf("expected transaction to be rolled back on panic")
		}
		if tx.committed {
			t.Fatalf("expected transaction not to be committed on panic")
		}
	}()

	_ = WithTenantTx(context.Background(), beginner, "550e8400-e29b-41d4-a716-446655440000", func(_ context.Context, _ pgx.Tx) error {
		panic("boom")
	})
}

func TestWithReadOnlyTenantTx_SetsReadOnlyAccessMode(t *testing.T) {
	tx := &fakeTx{}
	beginner := &fakeBeginner{tx: tx}

	err := WithReadOnlyTenantTx(context.Background(), beginner, "550e8400-e29b-41d4-a716-446655440000", func(_ context.Context, _ pgx.Tx) error {
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if beginner.lastOpt.AccessMode != pgx.ReadOnly {
		t.Fatalf("expected pgx.ReadOnly, got %v", beginner.lastOpt.AccessMode)
	}
}
