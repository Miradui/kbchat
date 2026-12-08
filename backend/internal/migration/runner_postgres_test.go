package migration

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func runnerDB(t *testing.T) (context.Context, *pgx.Conn, func() *pgx.Conn) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("RAG_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("RAG_TEST_POSTGRES_DSN is required for isolated PostgreSQL migration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test database: %s", SafeError(err))
	}
	schema := "rag_migration_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(SafeError(err))
	}
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(clean, "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Errorf("cleanup schema: %s", SafeError(err))
		}
		_ = admin.Close(clean)
	})
	connect := func() *pgx.Conn {
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connect: %s", SafeError(err))
		}
		if _, err = c.Exec(ctx, "SET search_path = "+quoted+", public; SET lock_timeout = '5s'; SET statement_timeout = '20s'"); err != nil {
			t.Fatal(SafeError(err))
		}
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		return c
	}
	return ctx, connect(), connect
}
func count(t *testing.T, ctx context.Context, c *pgx.Conn, query string) int {
	t.Helper()
	var n int
	if err := c.QueryRow(ctx, query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func TestPostgresRunnerTargetRepeatAndIdentity(t *testing.T) {
	ctx, c, _ := runnerDB(t)
	files := []Migration{fixture("010_a.sql", "CREATE TABLE effects(n int); INSERT INTO effects VALUES (1)"), fixture("010_b.sql", "INSERT INTO effects VALUES (2)"), fixture("049_a.sql", "INSERT INTO effects VALUES (3)"), fixture("049_b.sql", "INSERT INTO effects VALUES (4)")}
	r, err := Run(ctx, c, files, Options{Target: "049_a.sql"})
	if err != nil || r.Applied != 3 {
		t.Fatalf("target: %+v %v", r, err)
	}
	if count(t, ctx, c, "SELECT count(*) FROM effects") != 3 {
		t.Fatal("missing predecessors")
	}
	r, err = Run(ctx, c, files, Options{})
	if err != nil || r.Applied != 1 {
		t.Fatalf("remaining: %+v %v", r, err)
	}
	r, err = Run(ctx, c, files, Options{})
	if err != nil || r.Applied != 0 || count(t, ctx, c, "SELECT count(*) FROM effects") != 4 {
		t.Fatalf("repeat: %+v %v", r, err)
	}
	if count(t, ctx, c, "SELECT count(*) FROM schema_migrations") != 4 {
		t.Fatal("filename identity lost")
	}
}
func TestPostgresRunnerFailureRollsBackAndRetries(t *testing.T) {
	ctx, c, _ := runnerDB(t)
	files := []Migration{fixture("001_base.sql", "CREATE TABLE effects(n int); INSERT INTO effects VALUES(1)"), fixture("002_fail.sql", "INSERT INTO effects VALUES(2); SELECT * FROM missing_dependency"), fixture("003_last.sql", "INSERT INTO effects VALUES(3)")}
	if _, err := Run(ctx, c, files, Options{}); err == nil {
		t.Fatal("expected failure")
	}
	if count(t, ctx, c, "SELECT count(*) FROM effects") != 1 || count(t, ctx, c, "SELECT count(*) FROM schema_migrations") != 1 {
		t.Fatal("failed file leaked writes or ledger")
	}
	if _, err := c.Exec(ctx, "CREATE TABLE missing_dependency(n int)"); err != nil {
		t.Fatal(err)
	}
	r, err := Run(ctx, c, files, Options{})
	if err != nil || r.Applied != 2 || count(t, ctx, c, "SELECT count(*) FROM effects") != 3 {
		t.Fatalf("retry: %+v %v", r, err)
	}
}
func TestPostgresRunnerRejectsLedgerChangesBeforePending(t *testing.T) {
	for _, mutation := range []string{"checksum", "unknown", "columns"} {
		t.Run(mutation, func(t *testing.T) {
			ctx, c, _ := runnerDB(t)
			files := []Migration{fixture("001_base.sql", "CREATE TABLE effects(n int)"), fixture("002_pending.sql", "INSERT INTO effects VALUES(1)")}
			if _, err := Run(ctx, c, files, Options{Target: "001_base.sql"}); err != nil {
				t.Fatal(err)
			}
			var sql string
			switch mutation {
			case "checksum":
				sql = "UPDATE schema_migrations SET sha256=repeat('a',64)"
			case "unknown":
				sql = "UPDATE schema_migrations SET filename='000_unknown.sql'"
			case "columns":
				sql = "ALTER TABLE schema_migrations ALTER COLUMN source DROP NOT NULL"
			}
			if _, err := c.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			if _, err := Run(ctx, c, files, Options{}); err == nil {
				t.Fatal("invalid ledger accepted")
			}
			if count(t, ctx, c, "SELECT count(*) FROM effects") != 0 {
				t.Fatal("pending ran before validation")
			}
		})
	}
}
func TestPostgresRunnerStatusDoesNotWrite(t *testing.T) {
	ctx, c, _ := runnerDB(t)
	files := []Migration{fixture("001_base.sql", "CREATE TABLE effects(n int)")}
	r, err := Run(ctx, c, files, Options{StatusOnly: true})
	if err != nil || r.Applied != 0 || r.Migrations[0].State != "pending" {
		t.Fatalf("status: %+v %v", r, err)
	}
	if count(t, ctx, c, "SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relname IN ('effects','schema_migrations')") != 0 {
		t.Fatal("status wrote schema")
	}
	if _, err := Run(ctx, c, files, Options{}); err != nil {
		t.Fatal(err)
	}
	r, err = Run(ctx, c, files, Options{StatusOnly: true})
	if err != nil || r.Migrations[0].State != "applied" || r.Applied != 0 {
		t.Fatalf("applied status: %+v %v", r, err)
	}
}
func TestPostgresRunnerConcurrentConnectionsApplyOnce(t *testing.T) {
	ctx, c, connect := runnerDB(t)
	other := connect()
	files := []Migration{fixture("001_base.sql", "CREATE TABLE effects(n int); SELECT pg_sleep(0.1); INSERT INTO effects VALUES(1)")}
	start := make(chan struct{})
	results := make(chan Result, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, conn := range []*pgx.Conn{c, other} {
		wg.Add(1)
		go func(conn *pgx.Conn) {
			defer wg.Done()
			<-start
			r, err := Run(ctx, conn, files, Options{})
			results <- r
			errs <- err
		}(conn)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	total := 0
	for r := range results {
		total += r.Applied
	}
	if total != 1 || count(t, ctx, c, "SELECT count(*) FROM effects") != 1 {
		t.Fatalf("applied %d times", total)
	}
}
func TestPostgresRunnerLockCancellation(t *testing.T) {
	ctx, c, connect := runnerDB(t)
	blocked := connect()
	var db, schema string
	if err := c.QueryRow(ctx, "SELECT current_database(),current_schema()").Scan(&db, &schema); err != nil {
		t.Fatal(err)
	}
	key := lockKey(db, schema)
	if _, err := c.Exec(ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", key) }()
	deadline, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err := Run(deadline, blocked, []Migration{fixture("001_base.sql", "CREATE TABLE effects(n int)")}, Options{})
	if err == nil {
		t.Fatal("lock deadline ignored")
	}
	if count(t, ctx, c, "SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relname IN ('effects','schema_migrations')") != 0 {
		t.Fatal("canceled lock waiter wrote")
	}
}
func TestPostgresRunnerEmptyLedgerDoesNotBypassLegacyInspection(t *testing.T) {
	ctx, c, _ := runnerDB(t)
	files := []Migration{fixture("001_base.sql", "CREATE TABLE effects(n int)")}
	table := `CREATE TABLE schema_migrations(filename TEXT PRIMARY KEY,sha256 TEXT NOT NULL,applied_at TIMESTAMPTZ NOT NULL DEFAULT now(),source TEXT NOT NULL)`
	if _, err := c.Exec(ctx, table+"; CREATE TABLE unknown_business(id int)"); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, c, files, Options{}); err == nil {
		t.Fatal("unknown legacy schema accepted with empty ledger")
	}
	if n := count(t, ctx, c, "SELECT count(*) FROM schema_migrations"); n != 0 {
		t.Fatal(fmt.Sprintf("wrote %d records", n))
	}
}

func TestPostgresRunnerLedgerInsertFailureRollsBackSQL(t *testing.T) {
	ctx, c, _ := runnerDB(t)
	files := []Migration{fixture("001_base.sql", "CREATE TABLE effects(n int)"), fixture("002_pending.sql", "INSERT INTO effects VALUES(2)")}
	if _, err := Run(ctx, c, files, Options{Target: "001_base.sql"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `CREATE FUNCTION reject_record() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''fixture ledger write failed''; END'; CREATE TRIGGER reject_record BEFORE INSERT ON schema_migrations FOR EACH ROW EXECUTE FUNCTION reject_record()`); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, c, files, Options{}); err == nil {
		t.Fatal("expected ledger failure")
	}
	if count(t, ctx, c, "SELECT count(*) FROM effects") != 0 || count(t, ctx, c, "SELECT count(*) FROM schema_migrations") != 1 {
		t.Fatal("SQL committed without ledger")
	}
	if _, err := c.Exec(ctx, `DROP TRIGGER reject_record ON schema_migrations`); err != nil {
		t.Fatal(err)
	}
	if r, err := Run(ctx, c, files, Options{}); err != nil || r.Applied != 1 {
		t.Fatalf("retry: %+v %v", r, err)
	}
}

func TestPostgresRunnerHistoricalSchemaConflictStopsBeforeWrites(t *testing.T) {
	ctx, c, _ := runnerDB(t)
	other := "conflict_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{other}.Sanitize()
	if _, err := c.Exec(ctx, "CREATE SCHEMA "+quoted+"; CREATE TABLE "+quoted+".unrelated(n int CONSTRAINT knowledge_bases_visibility_check CHECK(n>0))"); err != nil {
		t.Fatal(err)
	}
	defer c.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE")
	if _, err := Run(ctx, c, repositoryMigrations(t), Options{}); err == nil || !strings.Contains(err.Error(), "cross-schema") {
		t.Fatalf("unsafe historical bootstrap accepted: %v", err)
	}
	if count(t, ctx, c, "SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind='r'") != 0 {
		t.Fatal("conflict wrote application tables")
	}
}
