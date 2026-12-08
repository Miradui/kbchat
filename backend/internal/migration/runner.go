// Package migration applies immutable SQL files with a PostgreSQL ledger.
package migration

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Migration struct {
	Name   string
	SQL    []byte
	SHA256 string
}
type Options struct {
	Target     string
	StatusOnly bool
	OnEvent    func(Event)
}
type Event struct {
	Name  string
	State string
}
type Status struct {
	Name   string
	State  string
	Source string
}
type Result struct {
	Applied    int
	Adopted    int
	Migrations []Status
}

var safeFilename = regexp.MustCompile(`^[0-9]+_[A-Za-z0-9_]+\.sql$`)

func LoadMigrations(dir string) ([]Migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, errors.New("read migration directory failed")
	}
	var files []Migration
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		if !safeFilename.MatchString(entry.Name()) || !entry.Type().IsRegular() {
			return nil, errors.New("invalid migration file")
		}
		sql, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration %s failed", entry.Name())
		}
		sum := sha256.Sum256(sql)
		files = append(files, Migration{Name: entry.Name(), SQL: sql, SHA256: hex.EncodeToString(sum[:])})
	}
	if len(files) == 0 {
		return nil, errors.New("no migration files found")
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

// ValidateTarget can be called before opening a database connection.
func ValidateTarget(files []Migration, target string) error {
	if target == "" {
		return nil
	}
	if !safeFilename.MatchString(target) {
		return errors.New("migration must be a numbered .sql filename from migrations/")
	}
	for _, file := range files {
		if file.Name == target {
			return nil
		}
	}
	return fmt.Errorf("migration %s was not found in migrations/", target)
}

func prepare(files []Migration, target string) ([]Migration, error) {
	if len(files) == 0 {
		return nil, errors.New("no migration files found")
	}
	out := make([]Migration, len(files))
	seen := make(map[string]bool, len(files))
	for i, f := range files {
		if !safeFilename.MatchString(f.Name) || seen[f.Name] {
			return nil, errors.New("invalid or duplicate migration filename")
		}
		seen[f.Name] = true
		f.SQL = append([]byte(nil), f.SQL...)
		sum := sha256.Sum256(f.SQL)
		if f.SHA256 != hex.EncodeToString(sum[:]) {
			return nil, fmt.Errorf("migration %s checksum does not match loaded SQL", f.Name)
		}
		out[i] = f
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, ValidateTarget(out, target)
}

// SafeError omits database messages, detail, SQL text and connection credentials.
func SafeError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline exceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "operation canceled"
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "PostgreSQL SQLSTATE " + pgErr.Code
	}
	return "database operation failed"
}
func dbError(op string, err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", op, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", op, context.DeadlineExceeded)
	}
	return fmt.Errorf("%s: %s", op, SafeError(err))
}
func lockKey(database, schema string) int64 {
	sum := sha256.Sum256([]byte("kbchat/schema_migrations/v1\x00" + database + "\x00" + schema))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}
func rollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func Run(ctx context.Context, conn *pgx.Conn, files []Migration, opts Options) (Result, error) {
	var result Result
	files, err := prepare(files, opts.Target)
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if conn == nil {
		return result, errors.New("database connection is required")
	}
	if conn.PgConn().TxStatus() != 'I' {
		return result, errors.New("migration requires a connection outside a transaction")
	}
	var database, schema string
	if err = conn.QueryRow(ctx, "SELECT current_database(), current_schema()").Scan(&database, &schema); err != nil {
		return result, dbError("resolve migration schema", err)
	}
	key := lockKey(database, schema)
	// Install cleanup before waiting: cancellation can make the acquisition
	// response uncertain even when PostgreSQL acquired the session lock.
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, unlockErr := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", key); unlockErr != nil {
			// Closing the session is the final guarantee that its lock is released.
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer closeCancel()
			_ = conn.Close(closeCtx)
		}
	}()
	if _, err = conn.Exec(ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
		return result, dbError("acquire migration lock", err)
	}
	table := pgx.Identifier{schema, "schema_migrations"}.Sanitize()
	var exists bool
	if err = conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='schema_migrations')`, schema).Scan(&exists); err != nil {
		return result, dbError("inspect migration ledger", err)
	}
	recorded := map[string]string{}
	if exists {
		if err = validateLedger(ctx, conn, schema); err != nil {
			return result, err
		}
		recorded, err = readLedger(ctx, conn, table, files)
		if err != nil {
			return result, err
		}
	}
	var adoptable []string
	if len(recorded) == 0 {
		adoptable, err = InspectLegacy(ctx, conn, files)
		if err != nil {
			return result, err
		}
		known := map[string]bool{}
		for _, f := range files {
			known[f.Name] = true
		}
		for _, name := range adoptable {
			if !known[name] || recorded[name] != "" {
				return result, errors.New("legacy inspection returned invalid migration set")
			}
			recorded[name] = "adoptable"
		}
	}
	if err := validateHistoricalPrerequisites(ctx, conn, files, recorded, opts.Target); err != nil {
		return result, err
	}
	if !opts.StatusOnly && (!exists || len(adoptable) > 0) {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return result, dbError("begin migration adoption", err)
		}
		err = func() error {
			defer rollback(tx)
			if !exists {
				_, err := tx.Exec(ctx, `CREATE TABLE `+table+` (filename TEXT PRIMARY KEY, sha256 TEXT NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'), applied_at TIMESTAMPTZ NOT NULL DEFAULT now(), source TEXT NOT NULL CHECK (source IN ('applied','adopted')))`)
				if err != nil {
					return dbError("create migration ledger", err)
				}
			}
			for _, f := range files {
				if recorded[f.Name] == "adoptable" {
					if _, err := tx.Exec(ctx, "INSERT INTO "+table+" (filename,sha256,source) VALUES ($1,$2,'adopted')", f.Name, f.SHA256); err != nil {
						return dbError("adopt migration "+f.Name, err)
					}
				}
			}
			if err := tx.Commit(ctx); err != nil {
				return dbError("commit migration adoption", err)
			}
			return nil
		}()
		if err != nil {
			return result, err
		}
		for _, name := range adoptable {
			recorded[name] = "adopted"
			result.Adopted++
			if opts.OnEvent != nil {
				opts.OnEvent(Event{Name: name, State: "adopted"})
			}
		}
	}
	for _, f := range files {
		source := recorded[f.Name]
		state := "pending"
		if source == "adoptable" {
			state = "adoptable"
		} else if source != "" {
			state = "applied"
		}
		if !opts.StatusOnly && source == "" && (opts.Target == "" || f.Name <= opts.Target) {
			if err = ctx.Err(); err != nil {
				return result, err
			}
			if opts.OnEvent != nil {
				opts.OnEvent(Event{Name: f.Name, State: "applying"})
			}
			if err = apply(ctx, conn, table, f); err != nil {
				return result, err
			}
			result.Applied++
			state = "applied"
			source = "applied"
			if opts.OnEvent != nil {
				opts.OnEvent(Event{Name: f.Name, State: "applied"})
			}
		}
		result.Migrations = append(result.Migrations, Status{Name: f.Name, State: state, Source: source})
		if opts.StatusOnly && opts.OnEvent != nil {
			opts.OnEvent(Event{Name: f.Name, State: state})
		}
	}
	return result, nil
}

func apply(ctx context.Context, conn *pgx.Conn, table string, f Migration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return dbError("begin migration "+f.Name, err)
	}
	defer rollback(tx)
	if _, err = tx.Exec(ctx, string(f.SQL)); err != nil {
		return dbError("apply migration "+f.Name, err)
	}
	if _, err = tx.Exec(ctx, "INSERT INTO "+table+" (filename,sha256,source) VALUES ($1,$2,'applied')", f.Name, f.SHA256); err != nil {
		return dbError("record migration "+f.Name, err)
	}
	if err = tx.Commit(ctx); err != nil {
		return dbError("commit migration "+f.Name, err)
	}
	return nil
}

func validateLedger(ctx context.Context, conn *pgx.Conn, schema string) error {
	rows, err := conn.Query(ctx, `SELECT a.attname,pg_catalog.format_type(a.atttypid,a.atttypmod),a.attnotnull,c.relkind::text FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid=a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='schema_migrations' AND a.attnum>0 AND NOT a.attisdropped`, schema)
	if err != nil {
		return dbError("inspect ledger columns", err)
	}
	expected := map[string]string{"filename": "text", "sha256": "text", "applied_at": "timestamp with time zone", "source": "text"}
	valid := true
	count := 0
	for rows.Next() {
		var name, typ, kind string
		var required bool
		if err := rows.Scan(&name, &typ, &required, &kind); err != nil {
			rows.Close()
			return dbError("inspect ledger columns", err)
		}
		count++
		if expected[name] != typ || !required || kind != "r" {
			valid = false
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return dbError("inspect ledger columns", err)
	}
	if !valid || count != len(expected) {
		return errors.New("schema_migrations has incompatible columns")
	}
	var primary bool
	err = conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint k JOIN pg_catalog.pg_class c ON c.oid=k.conrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname='filename' WHERE n.nspname=$1 AND c.relname='schema_migrations' AND k.contype='p' AND k.conkey=ARRAY[a.attnum]::smallint[])`, schema).Scan(&primary)
	if err != nil {
		return dbError("inspect ledger primary key", err)
	}
	if !primary {
		return errors.New("schema_migrations requires a filename primary key")
	}
	return nil
}

func readLedger(ctx context.Context, conn *pgx.Conn, table string, files []Migration) (map[string]string, error) {
	checksums := map[string]string{}
	for _, f := range files {
		checksums[f.Name] = f.SHA256
	}
	rows, err := conn.Query(ctx, "SELECT filename,sha256,source FROM "+table+" ORDER BY filename")
	if err != nil {
		return nil, dbError("read migration ledger", err)
	}
	defer rows.Close()
	recorded := map[string]string{}
	for rows.Next() {
		var name, sum, source string
		if err := rows.Scan(&name, &sum, &source); err != nil {
			return nil, dbError("read migration ledger", err)
		}
		expected, ok := checksums[name]
		if !ok {
			return nil, errors.New("migration ledger contains a file absent from this package")
		}
		if expected != sum {
			return nil, fmt.Errorf("migration %s checksum differs from ledger", name)
		}
		if source != "applied" && source != "adopted" {
			return nil, errors.New("migration ledger contains an invalid source")
		}
		recorded[name] = source
	}
	if err := rows.Err(); err != nil {
		return nil, dbError("read migration ledger", err)
	}
	return recorded, nil
}
