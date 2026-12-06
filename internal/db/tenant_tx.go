package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// tenantSessionVar is the PostgreSQL session setting read by RLS policies.
	tenantSessionVar = "app.current_tenant_id"

	// setLocalTenantSQL is the parameterized equivalent of
	// `SET LOCAL app.current_tenant_id = $1`. PostgreSQL utility statements
	// (SET / SET LOCAL) do not accept $1 bind parameters in the extended query
	// protocol; set_config(..., is_local => true) applies strictly to the
	// current transaction and is cleared automatically on COMMIT or ROLLBACK.
	setLocalTenantSQL = "SELECT set_config('app.current_tenant_id', $1, true)"

	nilUUID         = "00000000-0000-0000-0000-000000000000"
	rollbackTimeout = 5 * time.Second
)

var (
	// ErrInvalidTenantID is returned when a tenant ID is empty, malformed, or the nil UUID.
	ErrInvalidTenantID = errors.New("invalid tenant id")

	// ErrNilTxBeginner is returned when no database pool or connection is provided.
	ErrNilTxBeginner = errors.New("db transaction beginner is nil")

	// ErrNilTxFunc is returned when the transaction callback is nil.
	ErrNilTxFunc = errors.New("transaction callback is nil")
)

// TxBeginner is satisfied by *pgxpool.Pool and *pgx.Conn.
type TxBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// WithTenantTx executes fn inside a PostgreSQL transaction scoped to tenantID
// via transaction-local `app.current_tenant_id` for Row Level Security (RLS).
func WithTenantTx(
	ctx context.Context,
	db TxBeginner,
	tenantID string,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	return WithTenantTxOptions(ctx, db, tenantID, pgx.TxOptions{}, fn)
}

// WithReadOnlyTenantTx executes fn inside a read-only PostgreSQL transaction
// scoped to tenantID for Row Level Security (RLS).
func WithReadOnlyTenantTx(
	ctx context.Context,
	db TxBeginner,
	tenantID string,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	return WithTenantTxOptions(ctx, db, tenantID, pgx.TxOptions{
		AccessMode: pgx.ReadOnly,
	}, fn)
}

// WithTenantTxOptions executes fn inside a PostgreSQL transaction with custom
// pgx.TxOptions, setting `app.current_tenant_id` locally for the transaction
// before invoking fn.
func WithTenantTxOptions(
	ctx context.Context,
	db TxBeginner,
	tenantID string,
	opts pgx.TxOptions,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	if db == nil {
		return ErrNilTxBeginner
	}
	if fn == nil {
		return ErrNilTxFunc
	}

	normalizedTenantID, err := validateTenantUUID(tenantID)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin tenant transaction: %w", err)
	}

	committed := false
	defer func() {
		if committed {
			return
		}
		rollbackCtx := ctx
		var cancel context.CancelFunc
		if rollbackCtx.Err() != nil {
			rollbackCtx, cancel = context.WithTimeout(context.Background(), rollbackTimeout)
			defer cancel()
		}
		_ = tx.Rollback(rollbackCtx)
	}()

	if _, err := tx.Exec(ctx, setLocalTenantSQL, normalizedTenantID); err != nil {
		return fmt.Errorf("set local %s: %w", tenantSessionVar, err)
	}

	if err := fn(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tenant transaction: %w", err)
	}
	committed = true

	return nil
}

// validateTenantUUID verifies a canonical 36-character UUID and rejects the nil UUID.
func validateTenantUUID(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 36 {
		return "", fmt.Errorf("%w: must be a 36-character UUID", ErrInvalidTenantID)
	}
	if s == nilUUID {
		return "", fmt.Errorf("%w: nil UUID is not allowed", ErrInvalidTenantID)
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return "", fmt.Errorf("%w: invalid hyphen position", ErrInvalidTenantID)
			}
			continue
		}
		if !isLowerHex(c) {
			return "", fmt.Errorf("%w: invalid hex character", ErrInvalidTenantID)
		}
	}

	return s, nil
}

func isLowerHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}
