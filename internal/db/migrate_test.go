package db

import (
	"strings"
	"testing"
)

func TestLoadMigrationsParsesAllEmbeddedFiles(t *testing.T) {
	migrations, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations failed: %v", err)
	}
	if len(migrations) < 11 {
		t.Fatalf("expected at least 11 embedded migrations, got %d", len(migrations))
	}

	var prev int64
	for _, m := range migrations {
		if m.Version <= prev {
			t.Fatalf("migrations not strictly sorted: version %d after %d (%s)", m.Version, prev, m.Filename)
		}
		prev = m.Version

		if strings.TrimSpace(m.UpSQL) == "" {
			t.Fatalf("migration %s has empty UpSQL", m.Filename)
		}
		if strings.Contains(m.UpSQL, "+goose") {
			t.Fatalf("migration %s UpSQL still contains goose directive", m.Filename)
		}
		if strings.Contains(m.UpSQL, "DROP TABLE IF EXISTS tenants") {
			t.Fatalf("migration %s UpSQL leaked Down section", m.Filename)
		}
	}
}

func TestExtractGooseUpSQL(t *testing.T) {
	raw := "-- +goose Up\r\n-- +goose StatementBegin\r\nCREATE TABLE foo (id INT);\r\n-- +goose StatementEnd\r\n-- +goose Down\r\nDROP TABLE foo;\r\n"
	got, err := extractGooseUpSQL(raw)
	if err != nil {
		t.Fatalf("extractGooseUpSQL failed: %v", err)
	}
	if got != "CREATE TABLE foo (id INT);" {
		t.Fatalf("unexpected UpSQL: %q", got)
	}

	if _, err := extractGooseUpSQL("CREATE TABLE foo (id INT);"); err == nil {
		t.Fatal("expected error when '-- +goose Up' directive is missing")
	}
}
