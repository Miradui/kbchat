package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func fixture(name, sql string) Migration {
	sum := sha256.Sum256([]byte(sql))
	return Migration{Name: name, SQL: []byte(sql), SHA256: hex.EncodeToString(sum[:])}
}
func TestLoadMigrationsFullNamesAndBytes(t *testing.T) {
	dir := t.TempDir()
	names := []string{"049_b.sql", "010_b.sql", "049_a.sql", "010_a.sql"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("SELECT 1;\r\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := LoadMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"010_a.sql", "010_b.sql", "049_a.sql", "049_b.sql"}
	for i, file := range files {
		if file.Name != want[i] || file.SHA256 != fixture(want[i], "SELECT 1;\r\n").SHA256 {
			t.Fatalf("unexpected file: %+v", file)
		}
	}
}
func TestValidateTargetAndPrepareBeforeDatabase(t *testing.T) {
	files := []Migration{fixture("010_a.sql", "SELECT 1")}
	for _, target := range []string{"../010_a.sql", `..\010_a.sql`, "010_a.txt", "011_missing.sql"} {
		if _, err := Run(context.Background(), nil, files, Options{Target: target}); err == nil || strings.Contains(err.Error(), "connection is required") {
			t.Fatalf("invalid target reached database: %s: %v", target, err)
		}
	}
	if err := ValidateTarget(files, "010_a.sql"); err != nil {
		t.Fatal(err)
	}
	files[0].SQL = []byte("changed")
	if _, err := prepare(files, ""); err == nil {
		t.Fatal("changed SQL accepted")
	}
}
func TestSafeErrorDoesNotLeakConnectionOrServerDetails(t *testing.T) {
	err := &pgconn.PgError{Code: "23505", Message: "secret", Detail: "postgres://private", InternalQuery: "SELECT secret"}
	if got := SafeError(err); got != "PostgreSQL SQLSTATE 23505" {
		t.Fatal(got)
	}
	if lockKey("db", "a") != lockKey("db", "a") || lockKey("db", "a") == lockKey("db", "b") {
		t.Fatal("unstable or unscoped lock key")
	}
}
