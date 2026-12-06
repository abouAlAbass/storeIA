package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/db"
	"storestore/internal/tracking"
)

const (
	DefaultOutboxPollInterval    = 1 * time.Second
	DefaultOutboxBatchSize       = 20
	DefaultOutboxConcurrency     = 4
	DefaultOutboxBaseBackoff     = 5 * time.Second
	DefaultOutboxMaxBackoff      = 15 * time.Minute
	DefaultOutboxEventTimeout    = 15 * time.Second
	DefaultOutboxShutdownTimeout = 15 * time.Second
	maxStoredErrorLen            = 1000
)

// OutboxEvent represents a single row claimed from the PostgreSQL outbox_events table.
type OutboxEvent struct {
	ID             string
	TenantID       string
	IdempotencyKey string
	EventType      string
	AggregateType  string
	AggregateID    string
	Payload        []byte
	Status         string
	Attempts       int16
	MaxAttempts    int16
	NextAttemptAt  time.Time
	CreatedAt      time.Time
}

// EventHandler processes a single claimed outbox event.
type EventHandler func(ctx context.Context, ev OutboxEvent) error

// OutboxStore abstracts PostgreSQL outbox claiming and state transitions.
type OutboxStore interface {
	ClaimPending(ctx context.Context, limit int) ([]OutboxEvent, error)
	MarkCompleted(ctx context.Context, tenantID, eventID string) error
	MarkRetry(ctx context.Context, tenantID, eventID string, nextAttemptAt time.Time, lastErr string) error
	MarkDead(ctx context.Context, tenantID, eventID string, lastErr string) error
}

// outboxPool is the minimal subset of *pgxpool.Pool required by PGXOutboxStore.
type outboxPool interface {
	db.TxBeginner
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

const claimPendingOutboxSQL = `
	SELECT
		id::text,
		tenant_id::text,
		idempotency_key,
		event_type,
		aggregate_type,
		aggregate_id::text,
		payload,
		status,
		attempts,
		max_attempts,
		next_attempt_at,
		created_at
	FROM claim_pending_outbox_events($1)
`

// PGXOutboxStore implements OutboxStore on top of PostgreSQL using the SECURITY DEFINER
// `claim_pending_outbox_events(INT)` function (FOR UPDATE SKIP LOCKED) for cross-tenant
// claiming and RLS-scoped tenant transactions for state updates.
type PGXOutboxStore struct {
	pool outboxPool
}

// NewPGXOutboxStore creates a PostgreSQL-backed OutboxStore.
func NewPGXOutboxStore(pool *pgxpool.Pool) *PGXOutboxStore {
	if pool == nil {
		return &PGXOutboxStore{}
	}
	return &PGXOutboxStore{pool: pool}
}

// ClaimPending atomically claims up to limit pending outbox events whose next_attempt_at <= now()
// by invoking the PostgreSQL SECURITY DEFINER function claim_pending_outbox_events(p_limit),
// avoiding RLS deadlocks without granting BYPASSRLS to the application pool.
func (s *PGXOutboxStore) ClaimPending(ctx context.Context, limit int) ([]OutboxEvent, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("outbox store pool is nil")
	}
	if limit <= 0 {
		limit = DefaultOutboxBatchSize
	}

	rows, err := s.pool.Query(ctx, claimPendingOutboxSQL, limit)
	if err != nil {
		return nil, fmt.Errorf("claim pending outbox events: %w", err)
	}
	defer rows.Close()

	events := make([]OutboxEvent, 0, limit)
	for rows.Next() {
		var ev OutboxEvent
		if err := rows.Scan(
			&ev.ID,
			&ev.TenantID,
			&ev.IdempotencyKey,
			&ev.EventType,
			&ev.AggregateType,
			&ev.AggregateID,
			&ev.Payload,
			&ev.Status,
			&ev.Attempts,
			&ev.MaxAttempts,
			&ev.NextAttemptAt,
			&ev.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan claimed outbox event: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate claimed outbox events: %w", err)
	}

	return events, nil
}

// MarkCompleted transitions a claimed outbox event to 'completed' inside an RLS-scoped tenant transaction.
func (s *PGXOutboxStore) MarkCompleted(ctx context.Context, tenantID, eventID string) error {
	if s == nil || s.pool == nil {
		return errors.New("outbox store pool is nil")
	}
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE outbox_events
			SET status = 'completed',
			    processed_at = now(),
			    last_error = NULL
			WHERE tenant_id = $1 AND id = $2
		`, tenantID, eventID); err != nil {
			return fmt.Errorf("mark outbox event completed: %w", err)
		}
		return nil
	})
}

// MarkRetry schedules a retry with exponential backoff (or marks 'dead' if attempts >= max_attempts)
// inside an RLS-scoped tenant transaction.
func (s *PGXOutboxStore) MarkRetry(ctx context.Context, tenantID, eventID string, nextAttemptAt time.Time, lastErr string) error {
	if s == nil || s.pool == nil {
		return errors.New("outbox store pool is nil")
	}
	truncatedErr := truncateError(lastErr)
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE outbox_events
			SET status = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'pending' END,
			    next_attempt_at = $3,
			    last_error = $4,
			    locked_at = NULL
			WHERE tenant_id = $1 AND id = $2
		`, tenantID, eventID, nextAttemptAt, truncatedErr); err != nil {
			return fmt.Errorf("mark outbox event retry: %w", err)
		}
		return nil
	})
}

// MarkDead permanently transitions an outbox event to 'dead' inside an RLS-scoped tenant transaction.
func (s *PGXOutboxStore) MarkDead(ctx context.Context, tenantID, eventID string, lastErr string) error {
	if s == nil || s.pool == nil {
		return errors.New("outbox store pool is nil")
	}
	truncatedErr := truncateError(lastErr)
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE outbox_events
			SET status = 'dead',
			    last_error = $3,
			    locked_at = NULL
			WHERE tenant_id = $1 AND id = $2
		`, tenantID, eventID, truncatedErr); err != nil {
			return fmt.Errorf("mark outbox event dead: %w", err)
		}
		return nil
	})
}

// OutboxWorkerConfig configures OutboxWorker.
type OutboxWorkerConfig struct {
	Store           OutboxStore
	Logger          *slog.Logger
	PollInterval    time.Duration
	BatchSize       int
	Concurrency     int
	BaseBackoff     time.Duration
	MaxBackoff      time.Duration
	EventTimeout    time.Duration
	ShutdownTimeout time.Duration
	Now             func() time.Time
}

// OutboxWorker polls PostgreSQL outbox_events asynchronously using SKIP LOCKED,
// dispatches events to registered handlers with exponential backoff, and drains
// in-flight work cleanly on graceful shutdown.
type OutboxWorker struct {
	store           OutboxStore
	logger          *slog.Logger
	pollInterval    time.Duration
	batchSize       int
	concurrency     int
	baseBackoff     time.Duration
	maxBackoff      time.Duration
	eventTimeout    time.Duration
	shutdownTimeout time.Duration
	now             func() time.Time

	mu       sync.RWMutex
	handlers map[string]EventHandler
}

// NewOutboxWorker constructs an OutboxWorker with low-memory bounded defaults.
func NewOutboxWorker(cfg OutboxWorkerConfig) *OutboxWorker {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultOutboxPollInterval
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultOutboxBatchSize
	}
	concurrency := cfg.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultOutboxConcurrency
	}
	baseBackoff := cfg.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = DefaultOutboxBaseBackoff
	}
	maxBackoff := cfg.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = DefaultOutboxMaxBackoff
	}
	eventTimeout := cfg.EventTimeout
	if eventTimeout <= 0 {
		eventTimeout = DefaultOutboxEventTimeout
	}
	shutdownTimeout := cfg.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = DefaultOutboxShutdownTimeout
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &OutboxWorker{
		store:           cfg.Store,
		logger:          logger,
		pollInterval:    pollInterval,
		batchSize:       batchSize,
		concurrency:     concurrency,
		baseBackoff:     baseBackoff,
		maxBackoff:      maxBackoff,
		eventTimeout:    eventTimeout,
		shutdownTimeout: shutdownTimeout,
		now:             nowFn,
		handlers:        make(map[string]EventHandler),
	}
}

// Register binds an EventHandler to an outbox event_type (e.g. "tracking.purchase").
func (w *OutboxWorker) Register(eventType string, handler EventHandler) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handlers[eventType] = handler
}

// Run starts the outbox polling loop and blocks until ctx is cancelled and all
// in-flight events have drained (or ShutdownTimeout expires).
func (w *OutboxWorker) Run(ctx context.Context) error {
	if w.store == nil {
		return errors.New("outbox worker store is nil")
	}

	w.logger.Info("outbox worker starting",
		slog.Duration("poll_interval", w.pollInterval),
		slog.Int("batch_size", w.batchSize),
		slog.Int("concurrency", w.concurrency),
	)

	// inflightCtx stays alive during graceful shutdown until shutdownCancel is invoked
	// after ShutdownTimeout, allowing active events to finish and update Postgres.
	inflightCtx, shutdownCancel := context.WithCancel(context.Background())
	defer shutdownCancel()

	sem := make(chan struct{}, w.concurrency)
	var wg sync.WaitGroup

	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			break
		}

		claimedCount, err := w.pollOnce(ctx, inflightCtx, sem, &wg)
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			w.logger.Error("outbox poll failed", slog.String("error", err.Error()))
		}

		// If a full batch was claimed, immediately poll again to drain backlog without delay.
		if claimedCount >= w.batchSize && ctx.Err() == nil {
			continue
		}

		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}

	w.logger.Info("outbox worker shutting down, draining in-flight events",
		slog.Duration("timeout", w.shutdownTimeout),
	)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	timer := time.NewTimer(w.shutdownTimeout)
	defer timer.Stop()

	select {
	case <-done:
		w.logger.Info("outbox worker stopped cleanly")
		return nil
	case <-timer.C:
		shutdownCancel()
		<-done
		w.logger.Warn("outbox worker shutdown timed out; cancelled remaining in-flight events")
		return context.DeadlineExceeded
	}
}

func (w *OutboxWorker) pollOnce(
	pollCtx context.Context,
	inflightCtx context.Context,
	sem chan struct{},
	wg *sync.WaitGroup,
) (int, error) {
	claimCtx, cancel := context.WithTimeout(pollCtx, w.eventTimeout)
	defer cancel()

	events, err := w.store.ClaimPending(claimCtx, w.batchSize)
	if err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, nil
	}

	for _, ev := range events {
		select {
		case sem <- struct{}{}:
		case <-pollCtx.Done():
			// Re-queue unclaimed-in-goroutine event for immediate retry on next startup.
			markCtx, markCancel := context.WithTimeout(inflightCtx, 5*time.Second)
			if markErr := w.store.MarkRetry(markCtx, ev.TenantID, ev.ID, w.now().UTC(), "worker shutting down before dispatch"); markErr != nil {
				w.logger.Error("failed to re-queue outbox event on shutdown",
					slog.String("event_id", ev.ID),
					slog.String("tenant_id", ev.TenantID),
					slog.String("event_type", ev.EventType),
					slog.String("error", markErr.Error()),
				)
			}
			markCancel()
			return len(events), pollCtx.Err()
		}

		wg.Add(1)
		go func(event OutboxEvent) {
			defer wg.Done()
			defer func() { <-sem }()
			w.processEvent(inflightCtx, event)
		}(ev)
	}

	return len(events), nil
}

func (w *OutboxWorker) processEvent(parentCtx context.Context, ev OutboxEvent) {
	w.mu.RLock()
	handler, ok := w.handlers[ev.EventType]
	w.mu.RUnlock()

	if !ok {
		w.logger.Warn("no outbox handler registered for event type",
			slog.String("event_id", ev.ID),
			slog.String("tenant_id", ev.TenantID),
			slog.String("event_type", ev.EventType),
		)
		markCtx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
		defer cancel()
		if markErr := w.store.MarkDead(markCtx, ev.TenantID, ev.ID, "no handler registered for event_type: "+ev.EventType); markErr != nil {
			w.logger.Error("failed to mark unhandled outbox event dead",
				slog.String("event_id", ev.ID),
				slog.String("tenant_id", ev.TenantID),
				slog.String("event_type", ev.EventType),
				slog.String("error", markErr.Error()),
			)
		}
		return
	}

	execCtx, cancel := context.WithTimeout(parentCtx, w.eventTimeout)
	defer cancel()

	err := handler(execCtx, ev)
	if err == nil {
		markCtx, markCancel := context.WithTimeout(parentCtx, 5*time.Second)
		defer markCancel()
		if markErr := w.store.MarkCompleted(markCtx, ev.TenantID, ev.ID); markErr != nil {
			w.logger.Error("failed to mark outbox event completed",
				slog.String("event_id", ev.ID),
				slog.String("tenant_id", ev.TenantID),
				slog.String("error", markErr.Error()),
			)
		}
		return
	}

	markCtx, markCancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer markCancel()

	if tracking.IsPermanentError(err) {
		w.logger.Error("outbox event failed permanently",
			slog.String("event_id", ev.ID),
			slog.String("tenant_id", ev.TenantID),
			slog.String("event_type", ev.EventType),
			slog.Int("attempts", int(ev.Attempts)),
			slog.String("error", err.Error()),
		)
		if markErr := w.store.MarkDead(markCtx, ev.TenantID, ev.ID, err.Error()); markErr != nil {
			w.logger.Error("failed to mark outbox event dead",
				slog.String("event_id", ev.ID),
				slog.String("error", markErr.Error()),
			)
		}
		return
	}

	delay := ComputeBackoff(ev.Attempts, w.baseBackoff, w.maxBackoff)
	nextAttemptAt := w.now().UTC().Add(delay)

	w.logger.Warn("outbox event failed, scheduling retry",
		slog.String("event_id", ev.ID),
		slog.String("tenant_id", ev.TenantID),
		slog.String("event_type", ev.EventType),
		slog.Int("attempts", int(ev.Attempts)),
		slog.Int("max_attempts", int(ev.MaxAttempts)),
		slog.Duration("backoff", delay),
		slog.String("error", err.Error()),
	)

	if markErr := w.store.MarkRetry(markCtx, ev.TenantID, ev.ID, nextAttemptAt, err.Error()); markErr != nil {
		w.logger.Error("failed to schedule outbox event retry",
			slog.String("event_id", ev.ID),
			slog.String("error", markErr.Error()),
		)
	}
}

// ComputeBackoff returns baseDelay * 2^(attempt-1), clamped to [baseDelay, maxDelay].
func ComputeBackoff(attempt int16, baseDelay, maxDelay time.Duration) time.Duration {
	if baseDelay <= 0 {
		baseDelay = DefaultOutboxBaseBackoff
	}
	if maxDelay < baseDelay {
		maxDelay = baseDelay
	}
	if attempt <= 1 {
		return baseDelay
	}

	exp := float64(attempt - 1)
	if exp > 30 {
		return maxDelay
	}
	scaled := float64(baseDelay) * math.Pow(2, exp)
	if scaled >= float64(maxDelay) || math.IsInf(scaled, 0) || math.IsNaN(scaled) {
		return maxDelay
	}
	return time.Duration(scaled)
}

func truncateError(msg string) string {
	if len(msg) <= maxStoredErrorLen {
		return msg
	}
	return msg[:maxStoredErrorLen]
}
