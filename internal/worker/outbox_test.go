package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/tracking"
)

type fakeOutboxStore struct {
	mu        sync.Mutex
	pending   []OutboxEvent
	completed []string
	retried   []retryRecord
	dead      []deadRecord
}

type retryRecord struct {
	eventID       string
	nextAttemptAt time.Time
	lastErr       string
}

type deadRecord struct {
	eventID string
	lastErr string
}

func (f *fakeOutboxStore) ClaimPending(_ context.Context, limit int) ([]OutboxEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pending) == 0 {
		return nil, nil
	}
	n := limit
	if n > len(f.pending) {
		n = len(f.pending)
	}
	claimed := make([]OutboxEvent, n)
	copy(claimed, f.pending[:n])
	f.pending = f.pending[n:]
	return claimed, nil
}

func (f *fakeOutboxStore) MarkCompleted(_ context.Context, _, eventID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed = append(f.completed, eventID)
	return nil
}

func (f *fakeOutboxStore) MarkRetry(_ context.Context, _, eventID string, nextAttemptAt time.Time, lastErr string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retried = append(f.retried, retryRecord{eventID: eventID, nextAttemptAt: nextAttemptAt, lastErr: lastErr})
	return nil
}

func (f *fakeOutboxStore) MarkDead(_ context.Context, _, eventID string, lastErr string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dead = append(f.dead, deadRecord{eventID: eventID, lastErr: lastErr})
	return nil
}

func TestComputeBackoff(t *testing.T) {
	t.Parallel()

	base := 5 * time.Second
	max := 1 * time.Minute

	cases := []struct {
		attempt int16
		want    time.Duration
	}{
		{0, 5 * time.Second},
		{1, 5 * time.Second},
		{2, 10 * time.Second},
		{3, 20 * time.Second},
		{4, 40 * time.Second},
		{5, 1 * time.Minute},  // clamped
		{10, 1 * time.Minute}, // clamped
	}

	for _, tc := range cases {
		if got := ComputeBackoff(tc.attempt, base, max); got != tc.want {
			t.Errorf("ComputeBackoff(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestOutboxWorker_CompletedRetryDeadAndGracefulShutdown(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC)
	store := &fakeOutboxStore{
		pending: []OutboxEvent{
			{ID: "ev-ok", TenantID: "t1", EventType: "test.ok", Attempts: 1, MaxAttempts: 5},
			{ID: "ev-retry", TenantID: "t1", EventType: "test.retry", Attempts: 2, MaxAttempts: 5},
			{ID: "ev-perm", TenantID: "t1", EventType: "test.perm", Attempts: 1, MaxAttempts: 5},
			{ID: "ev-slow", TenantID: "t1", EventType: "test.slow", Attempts: 1, MaxAttempts: 5},
		},
	}

	var slowStarted atomic.Bool
	var slowFinished atomic.Bool

	w := NewOutboxWorker(OutboxWorkerConfig{
		Store:           store,
		Logger:          slog.New(slog.NewJSONHandler(io.Discard, nil)),
		PollInterval:    20 * time.Millisecond,
		BatchSize:       10,
		Concurrency:     4,
		BaseBackoff:     5 * time.Second,
		MaxBackoff:      1 * time.Minute,
		EventTimeout:    2 * time.Second,
		ShutdownTimeout: 2 * time.Second,
		Now:             func() time.Time { return fixedNow },
	})

	w.Register("test.ok", func(_ context.Context, _ OutboxEvent) error {
		return nil
	})
	w.Register("test.retry", func(_ context.Context, _ OutboxEvent) error {
		return errors.New("temporary 503")
	})
	w.Register("test.perm", func(_ context.Context, _ OutboxEvent) error {
		return &tracking.PermanentError{Err: errors.New("invalid token 401")}
	})
	w.Register("test.slow", func(_ context.Context, _ OutboxEvent) error {
		slowStarted.Store(true)
		time.Sleep(80 * time.Millisecond)
		slowFinished.Store(true)
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- w.Run(ctx)
	}()

	// Wait until the slow handler starts, then trigger graceful shutdown.
	deadline := time.Now().Add(1 * time.Second)
	for !slowStarted.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !slowStarted.Load() {
		cancel()
		t.Fatal("slow handler did not start in time")
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("worker exited with error: %v", err)
	}

	if !slowFinished.Load() {
		t.Fatal("expected graceful shutdown to wait for in-flight slow handler")
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.completed) != 2 {
		t.Errorf("expected 2 completed events (ev-ok, ev-slow), got %v", store.completed)
	}
	if len(store.retried) != 1 || store.retried[0].eventID != "ev-retry" {
		t.Fatalf("expected 1 retried event (ev-retry), got %+v", store.retried)
	}
	wantNext := fixedNow.Add(10 * time.Second) // attempt 2 -> 5s * 2^(2-1) = 10s
	if !store.retried[0].nextAttemptAt.Equal(wantNext) {
		t.Errorf("nextAttemptAt = %v, want %v", store.retried[0].nextAttemptAt, wantNext)
	}
	if len(store.dead) != 1 || store.dead[0].eventID != "ev-perm" {
		t.Errorf("expected 1 dead event (ev-perm), got %+v", store.dead)
	}
}

type fakeTrackingLoader struct {
	cfg tracking.StoreTrackingConfig
}

func (f fakeTrackingLoader) LoadStoreTrackingConfig(_ context.Context, _, _ string) (tracking.StoreTrackingConfig, error) {
	return f.cfg, nil
}

type fakeTrackingSender struct {
	mu     sync.Mutex
	events []tracking.EventPayload
	err    error
}

func (f *fakeTrackingSender) SendEvent(_ context.Context, _ tracking.StoreTrackingConfig, ev tracking.EventPayload) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return f.err
}

func TestTrackingOutboxHandler_DispatchesMetaAndTikTok(t *testing.T) {
	t.Parallel()

	metaSender := &fakeTrackingSender{}
	ttSender := &fakeTrackingSender{}

	loader := fakeTrackingLoader{
		cfg: tracking.StoreTrackingConfig{
			StoreID:           "store-1",
			MetaPixelID:       "mp-1",
			MetaCAPIToken:     "mt-1",
			TikTokPixelID:     "tp-1",
			TikTokAccessToken: "tt-1",
			AdsCurrency:       "USD",
			AdsFXRateDZD:      220,
		},
	}

	handler := NewTrackingOutboxHandler(loader, metaSender, ttSender, slog.New(slog.NewJSONHandler(io.Discard, nil)))

	payloadBytes, _ := json.Marshal(tracking.EventPayload{
		EventName: tracking.EventPurchase,
		EventID:   "evt-123",
		StoreID:   "store-1",
		ValueDZD:  4400,
	})

	err := handler(context.Background(), OutboxEvent{
		ID:        "outbox-1",
		TenantID:  "tenant-1",
		EventType: tracking.OutboxEventTrackingPurchase,
		Payload:   payloadBytes,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(metaSender.events) != 1 || len(ttSender.events) != 1 {
		t.Fatalf("expected 1 event sent to meta and 1 to tiktok, got meta=%d tiktok=%d",
			len(metaSender.events), len(ttSender.events))
	}
}

type fakeOutboxRows struct {
	pgx.Rows
	events []OutboxEvent
	idx    int
	closed bool
	err    error
}

func (r *fakeOutboxRows) Next() bool {
	if r.idx >= len(r.events) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeOutboxRows) Scan(dest ...any) error {
	ev := r.events[r.idx-1]
	if len(dest) != 12 {
		return fmt.Errorf("expected 12 scan destinations, got %d", len(dest))
	}
	*(dest[0].(*string)) = ev.ID
	*(dest[1].(*string)) = ev.TenantID
	*(dest[2].(*string)) = ev.IdempotencyKey
	*(dest[3].(*string)) = ev.EventType
	*(dest[4].(*string)) = ev.AggregateType
	*(dest[5].(*string)) = ev.AggregateID
	*(dest[6].(*[]byte)) = ev.Payload
	*(dest[7].(*string)) = ev.Status
	*(dest[8].(*int16)) = ev.Attempts
	*(dest[9].(*int16)) = ev.MaxAttempts
	*(dest[10].(*time.Time)) = ev.NextAttemptAt
	*(dest[11].(*time.Time)) = ev.CreatedAt
	return nil
}

func (r *fakeOutboxRows) Close()     { r.closed = true }
func (r *fakeOutboxRows) Err() error { return r.err }

type recordedExec struct {
	sql  string
	args []any
}

type fakeOutboxTx struct {
	pgx.Tx
	execs      []recordedExec
	committed  bool
	rolledBack bool
}

func (t *fakeOutboxTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.execs = append(t.execs, recordedExec{sql: sql, args: args})
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (t *fakeOutboxTx) Commit(_ context.Context) error {
	t.committed = true
	return nil
}

func (t *fakeOutboxTx) Rollback(_ context.Context) error {
	t.rolledBack = true
	return nil
}

type fakeOutboxPool struct {
	querySQL  string
	queryArgs []any
	rows      *fakeOutboxRows
	queryErr  error

	txs []*fakeOutboxTx
}

func (p *fakeOutboxPool) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.querySQL = sql
	p.queryArgs = args
	if p.queryErr != nil {
		return nil, p.queryErr
	}
	return p.rows, nil
}

func (p *fakeOutboxPool) BeginTx(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	tx := &fakeOutboxTx{}
	p.txs = append(p.txs, tx)
	return tx, nil
}

func TestPGXOutboxStore_ClaimPending_CallsSecurityDefinerFunctionWithoutBypassingRLS(t *testing.T) {
	t.Parallel()

	// Ensure nil *pgxpool.Pool does not produce a typed-nil interface panic.
	if _, err := NewPGXOutboxStore(nil).ClaimPending(context.Background(), 5); err == nil {
		t.Fatal("expected error when calling ClaimPending on nil pool")
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	tenantA := "11111111-1111-1111-1111-111111111111"
	tenantB := "22222222-2222-2222-2222-222222222222"

	rows := &fakeOutboxRows{
		events: []OutboxEvent{
			{
				ID:             "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				TenantID:       tenantA,
				IdempotencyKey: "k-1",
				EventType:      "tracking.purchase",
				AggregateType:  "order",
				AggregateID:    "order-1",
				Payload:        []byte(`{"ok":true}`),
				Status:         "processing",
				Attempts:       1,
				MaxAttempts:    5,
				NextAttemptAt:  now,
				CreatedAt:      now.Add(-time.Minute),
			},
			{
				ID:             "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				TenantID:       tenantB,
				IdempotencyKey: "k-2",
				EventType:      "tracking.beacon",
				AggregateType:  "beacon",
				AggregateID:    "beacon-1",
				Payload:        []byte(`{"event":"PageView"}`),
				Status:         "processing",
				Attempts:       1,
				MaxAttempts:    5,
				NextAttemptAt:  now,
				CreatedAt:      now.Add(-30 * time.Second),
			},
		},
	}

	pool := &fakeOutboxPool{rows: rows}
	store := &PGXOutboxStore{pool: pool}

	// limit <= 0 must fall back to DefaultOutboxBatchSize.
	got, err := store.ClaimPending(context.Background(), 0)
	if err != nil {
		t.Fatalf("ClaimPending returned unexpected error: %v", err)
	}
	if !rows.closed {
		t.Fatal("expected pgx.Rows to be closed")
	}
	if len(pool.queryArgs) != 1 || pool.queryArgs[0] != DefaultOutboxBatchSize {
		t.Fatalf("expected limit arg %d, got %v", DefaultOutboxBatchSize, pool.queryArgs)
	}
	if !strings.Contains(pool.querySQL, "FROM claim_pending_outbox_events($1)") {
		t.Fatalf("expected ClaimPending to invoke claim_pending_outbox_events($1), got SQL:\n%s", pool.querySQL)
	}
	upperSQL := strings.ToUpper(pool.querySQL)
	if strings.Contains(upperSQL, "UPDATE OUTBOX_EVENTS") || strings.Contains(upperSQL, "ROW_SECURITY") {
		t.Fatalf("ClaimPending must not directly update outbox_events or alter row_security on the app pool; got SQL:\n%s", pool.querySQL)
	}
	if len(pool.txs) != 0 {
		t.Fatalf("expected ClaimPending not to open an ad-hoc transaction on app pool, got %d", len(pool.txs))
	}
	if len(got) != 2 || got[0].TenantID != tenantA || got[1].TenantID != tenantB {
		t.Fatalf("unexpected claimed events: %+v", got)
	}

	// Verify state transitions still run inside RLS-scoped tenant transactions.
	if err := store.MarkCompleted(context.Background(), tenantA, got[0].ID); err != nil {
		t.Fatalf("MarkCompleted returned unexpected error: %v", err)
	}
	if err := store.MarkRetry(context.Background(), tenantB, got[1].ID, now.Add(10*time.Second), "temporary error"); err != nil {
		t.Fatalf("MarkRetry returned unexpected error: %v", err)
	}
	if err := store.MarkDead(context.Background(), tenantB, got[1].ID, "permanent error"); err != nil {
		t.Fatalf("MarkDead returned unexpected error: %v", err)
	}
	if len(pool.txs) != 3 {
		t.Fatalf("expected 3 RLS tenant transactions for state updates, got %d", len(pool.txs))
	}
	for i, tx := range pool.txs {
		if !tx.committed {
			t.Fatalf("tx[%d] was not committed", i)
		}
		if len(tx.execs) != 2 {
			t.Fatalf("tx[%d]: expected 2 exec calls (set_config + UPDATE), got %d", i, len(tx.execs))
		}
		if !strings.Contains(tx.execs[0].sql, "set_config('app.current_tenant_id'") {
			t.Fatalf("tx[%d]: first statement must set app.current_tenant_id locally, got %q", i, tx.execs[0].sql)
		}
	}
}

func TestMigration00011_DefinesSecurityDefinerClaimFunction(t *testing.T) {
	t.Parallel()

	migPath := filepath.Join("..", "db", "migrations", "00011_outbox_claim_fn.sql")
	raw, err := os.ReadFile(migPath)
	if err != nil {
		t.Fatalf("read migration %s: %v", migPath, err)
	}
	sqlText := string(raw)

	requiredSnippets := []string{
		"CREATE POLICY outbox_events_worker_claim ON outbox_events",
		"CREATE OR REPLACE FUNCTION claim_pending_outbox_events(p_limit INT)",
		"RETURNS SETOF outbox_events",
		"LANGUAGE plpgsql",
		"SECURITY DEFINER",
		"SET search_path = public, pg_temp",
		"PERFORM set_config('app.outbox_worker', 'on', true);",
		"PERFORM set_config('app.outbox_worker', 'off', true);",
		"FOR UPDATE SKIP LOCKED",
		"DROP FUNCTION IF EXISTS claim_pending_outbox_events(INT);",
		"DROP POLICY IF EXISTS outbox_events_worker_claim ON outbox_events;",
	}
	for _, snippet := range requiredSnippets {
		if !strings.Contains(sqlText, snippet) {
			t.Errorf("migration 00011_outbox_claim_fn.sql missing required clause %q", snippet)
		}
	}
}

// TestPGXOutboxStore_ClaimPending_WithRLSEnforced_Integration verifies end-to-end against
// PostgreSQL that a non-privileged NOBYPASSRLS application pool cannot read outbox_events
// directly without app.current_tenant_id, yet PGXOutboxStore.ClaimPending successfully claims
// cross-tenant pending events via claim_pending_outbox_events(INT) with FOR UPDATE SKIP LOCKED
// and updates them inside tenant-scoped RLS transactions.
//
// Set TEST_DATABASE_URL (pointing to a migrated PostgreSQL database as a privileged user) to run.
func TestPGXOutboxStore_ClaimPending_WithRLSEnforced_Integration(t *testing.T) {
	adminDSN := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if adminDSN == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL RLS integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin pool: %v", err)
	}
	defer adminPool.Close()

	// Ensure a non-superuser, NOBYPASSRLS role exists to simulate the application pool.
	const appRole = "storestore_outbox_rls_test"
	const appPass = "outbox_rls_test_pw"
	if _, err := adminPool.Exec(ctx, fmt.Sprintf(`
		DO $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
				CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
			ELSE
				ALTER ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
			END IF;
		END $$;
	`, appRole, appRole, appPass, appRole, appPass)); err != nil {
		t.Fatalf("create NOBYPASSRLS test role: %v", err)
	}
	if _, err := adminPool.Exec(ctx, fmt.Sprintf(`
		GRANT USAGE ON SCHEMA public TO %s;
		GRANT SELECT, INSERT, UPDATE ON TABLE public.outbox_events TO %s;
		GRANT EXECUTE ON FUNCTION public.claim_pending_outbox_events(INT) TO %s;
	`, appRole, appRole, appRole)); err != nil {
		t.Fatalf("grant minimal privileges to test role: %v", err)
	}

	// Seed two tenants and one pending outbox event per tenant.
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var tenantA, tenantB string
	if err := adminPool.QueryRow(ctx, `
		INSERT INTO tenants (name, slug) VALUES ($1, $2) RETURNING id::text
	`, "RLS Tenant A", "rls-a-"+suffix).Scan(&tenantA); err != nil {
		t.Fatalf("insert tenantA: %v", err)
	}
	if err := adminPool.QueryRow(ctx, `
		INSERT INTO tenants (name, slug) VALUES ($1, $2) RETURNING id::text
	`, "RLS Tenant B", "rls-b-"+suffix).Scan(&tenantB); err != nil {
		t.Fatalf("insert tenantB: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = adminPool.Exec(cleanCtx, `DELETE FROM tenants WHERE id IN ($1::uuid, $2::uuid)`, tenantA, tenantB)
	})

	for _, tc := range []struct {
		tenantID string
		key      string
	}{
		{tenantA, "rls-test-a-" + suffix},
		{tenantB, "rls-test-b-" + suffix},
	} {
		if _, err := adminPool.Exec(ctx, `
			INSERT INTO outbox_events (tenant_id, idempotency_key, event_type, aggregate_type, aggregate_id, payload)
			VALUES ($1::uuid, $2, 'tracking.purchase', 'order', gen_random_uuid(), '{"ok":true}'::jsonb)
		`, tc.tenantID, tc.key); err != nil {
			t.Fatalf("insert outbox event for %s: %v", tc.tenantID, err)
		}
	}

	// Build DSN for the NOBYPASSRLS application pool.
	parsedDSN, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("parse TEST_DATABASE_URL: %v", err)
	}
	parsedDSN.User = url.UserPassword(appRole, appPass)

	appPool, err := pgxpool.New(ctx, parsedDSN.String())
	if err != nil {
		t.Fatalf("connect NOBYPASSRLS app pool: %v", err)
	}
	defer appPool.Close()

	// 1. Direct SELECT without app.current_tenant_id MUST return 0 rows (RLS enforced, not bypassed).
	var visibleDirect int
	if err := appPool.QueryRow(ctx, `SELECT count(*) FROM outbox_events`).Scan(&visibleDirect); err != nil {
		t.Fatalf("direct select on outbox_events failed: %v", err)
	}
	if visibleDirect != 0 {
		t.Fatalf("expected RLS to hide all rows on direct SELECT without tenant context, got %d", visibleDirect)
	}

	// 2. ClaimPending on the SAME NOBYPASSRLS pool MUST claim both tenants' pending events.
	store := NewPGXOutboxStore(appPool)
	claimed, err := store.ClaimPending(ctx, 10)
	if err != nil {
		t.Fatalf("ClaimPending failed on NOBYPASSRLS pool: %v", err)
	}

	foundA, foundB := "", ""
	for _, ev := range claimed {
		if ev.TenantID == tenantA && ev.IdempotencyKey == "rls-test-a-"+suffix {
			foundA = ev.ID
		}
		if ev.TenantID == tenantB && ev.IdempotencyKey == "rls-test-b-"+suffix {
			foundB = ev.ID
		}
	}
	if foundA == "" || foundB == "" {
		t.Fatalf("expected both tenantA and tenantB events to be claimed, got %+v", claimed)
	}

	// 3. Cross-tenant MarkCompleted (tenantA trying to update tenantB's event) MUST NOT affect tenantB's row.
	if err := store.MarkCompleted(ctx, tenantA, foundB); err != nil {
		t.Fatalf("MarkCompleted cross-tenant call returned error: %v", err)
	}
	var statusB string
	if err := adminPool.QueryRow(ctx, `SELECT status FROM outbox_events WHERE id = $1::uuid`, foundB).Scan(&statusB); err != nil {
		t.Fatalf("inspect tenantB event status: %v", err)
	}
	if statusB != "processing" {
		t.Fatalf("cross-tenant MarkCompleted bypassed RLS! tenantB status = %q, want 'processing'", statusB)
	}

	// 4. Legitimate tenant-scoped MarkCompleted succeeds.
	if err := store.MarkCompleted(ctx, tenantA, foundA); err != nil {
		t.Fatalf("MarkCompleted for tenantA failed: %v", err)
	}
	var statusA string
	if err := adminPool.QueryRow(ctx, `SELECT status FROM outbox_events WHERE id = $1::uuid`, foundA).Scan(&statusA); err != nil {
		t.Fatalf("inspect tenantA event status: %v", err)
	}
	if statusA != "completed" {
		t.Fatalf("tenantA status = %q, want 'completed'", statusA)
	}
}
