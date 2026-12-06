package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// migrationAdvisoryLockID is a fixed 64-bit key used with pg_advisory_lock to
// serialize concurrent migration runs across replicas during deployment.
const migrationAdvisoryLockID int64 = 728394610293847

// Migration represents a single parsed SQL migration file.
type Migration struct {
	Version  int64
	Filename string
	UpSQL    string
}

// LoadMigrations reads and parses all embedded Goose-formatted SQL migrations
// in ascending numeric version order.
func LoadMigrations() ([]Migration, error) {
	return loadMigrationsFromFS(migrationsFS, "migrations")
}

func loadMigrationsFromFS(fsys fs.FS, dir string) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations directory: %w", err)
	}

	migrations := make([]Migration, 0, len(entries))
	seen := make(map[int64]string, len(entries))

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version, err := parseMigrationVersion(entry.Name())
		if err != nil {
			return nil, fmt.Errorf("parse migration filename %q: %w", entry.Name(), err)
		}
		if prev, exists := seen[version]; exists {
			return nil, fmt.Errorf("duplicate migration version %d (%q and %q)", version, prev, entry.Name())
		}
		seen[version] = entry.Name()

		raw, err := fs.ReadFile(fsys, path.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		upSQL, err := extractGooseUpSQL(string(raw))
		if err != nil {
			return nil, fmt.Errorf("parse migration %q: %w", entry.Name(), err)
		}
		migrations = append(migrations, Migration{
			Version:  version,
			Filename: entry.Name(),
			UpSQL:    upSQL,
		})
	}

	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].Version < migrations[j].Version
	})
	return migrations, nil
}

// RunMigrations applies all pending embedded PostgreSQL migrations inside
// transactions, serialized by a PostgreSQL advisory lock.
func RunMigrations(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) (int, error) {
	if pool == nil {
		return 0, fmt.Errorf("db pool is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	migrations, err := LoadMigrations()
	if err != nil {
		return 0, err
	}
	if len(migrations) == 0 {
		return 0, nil
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return 0, fmt.Errorf("acquire connection for migrations: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationAdvisoryLockID); err != nil {
		return 0, fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationAdvisoryLockID)
	}()

	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    BIGINT PRIMARY KEY,
			filename   TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)
	`); err != nil {
		return 0, fmt.Errorf("ensure schema_migrations table: %w", err)
	}

	applied, err := loadAppliedVersions(ctx, conn)
	if err != nil {
		return 0, err
	}

	// Backwards compatibility: if an existing DB was previously migrated via the
	// goose CLI, import its applied versions once so we do not re-run them.
	if len(applied) == 0 {
		if imported, err := importLegacyGooseVersions(ctx, conn); err != nil {
			return 0, err
		} else if len(imported) > 0 {
			for v := range imported {
				applied[v] = true
			}
		}
	}

	count := 0
	for _, m := range migrations {
		if applied[m.Version] {
			continue
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			return count, fmt.Errorf("begin migration %s: %w", m.Filename, err)
		}

		if _, err := tx.Exec(ctx, m.UpSQL); err != nil {
			_ = tx.Rollback(ctx)
			return count, fmt.Errorf("execute migration %s: %w", m.Filename, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO schema_migrations (version, filename) VALUES ($1, $2)`,
			m.Version, m.Filename,
		); err != nil {
			_ = tx.Rollback(ctx)
			return count, fmt.Errorf("record migration %s: %w", m.Filename, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return count, fmt.Errorf("commit migration %s: %w", m.Filename, err)
		}

		count++
		logger.InfoContext(ctx, "applied database migration",
			slog.Int64("version", m.Version),
			slog.String("filename", m.Filename),
		)
	}

	return count, nil
}

func loadAppliedVersions(ctx context.Context, conn *pgxpool.Conn) (map[int64]bool, error) {
	rows, err := conn.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("query schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[int64]bool)
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan schema_migrations version: %w", err)
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate schema_migrations: %w", err)
	}
	return applied, nil
}

func importLegacyGooseVersions(ctx context.Context, conn *pgxpool.Conn) (map[int64]bool, error) {
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.goose_db_version') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check legacy goose_db_version table: %w", err)
	}
	if !exists {
		return nil, nil
	}

	rows, err := conn.Query(ctx, `SELECT version_id FROM goose_db_version WHERE is_applied = TRUE AND version_id > 0`)
	if err != nil {
		return nil, fmt.Errorf("query legacy goose_db_version: %w", err)
	}
	defer rows.Close()

	imported := make(map[int64]bool)
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan legacy goose version: %w", err)
		}
		imported[v] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate legacy goose_db_version: %w", err)
	}

	for v := range imported {
		if _, err := conn.Exec(ctx,
			`INSERT INTO schema_migrations (version, filename) VALUES ($1, $2) ON CONFLICT (version) DO NOTHING`,
			v, fmt.Sprintf("imported_from_goose_%05d", v),
		); err != nil {
			return nil, fmt.Errorf("import legacy goose version %d: %w", v, err)
		}
	}
	return imported, nil
}

func parseMigrationVersion(filename string) (int64, error) {
	idx := strings.IndexByte(filename, '_')
	if idx <= 0 {
		return 0, fmt.Errorf("expected numeric prefix before '_' in %q", filename)
	}
	v, err := strconv.ParseInt(filename[:idx], 10, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("invalid positive integer version prefix %q", filename[:idx])
	}
	return v, nil
}

// extractGooseUpSQL returns the SQL body between "-- +goose Up" and
// "-- +goose Down" (or EOF), stripping Goose statement delimiter directives.
func extractGooseUpSQL(raw string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var out []string
	inUp := false
	foundUp := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case "-- +goose Up":
			inUp = true
			foundUp = true
			continue
		case "-- +goose Down":
			inUp = false
			continue
		case "-- +goose StatementBegin", "-- +goose StatementEnd":
			continue
		}
		if inUp {
			out = append(out, line)
		}
	}

	if !foundUp {
		return "", fmt.Errorf("missing '-- +goose Up' directive")
	}
	sql := strings.TrimSpace(strings.Join(out, "\n"))
	if sql == "" {
		return "", fmt.Errorf("empty '-- +goose Up' section")
	}
	return sql, nil
}
