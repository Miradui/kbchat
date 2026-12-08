package migration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Separate databases avoid 004's historical unscoped constraint-name probe.
// Only an explicitly provided disposable test server may create these fixtures.
func legacyTestDatabase(t *testing.T) (*pgx.Conn, context.Context) {
	t.Helper()
	dsn := os.Getenv("RAG_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set RAG_TEST_POSTGRES_DSN for isolated migration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "rag_migration_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		admin.Exec(cleanup, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		admin.Close(cleanup)
	})
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = name
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	for _, sql := range []string{"SET TIME ZONE 'UTC'", "CREATE EXTENSION IF NOT EXISTS vector", "CREATE EXTENSION IF NOT EXISTS pg_search"} {
		if _, err = conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	return conn, ctx
}

func repositoryMigrations(t *testing.T) []Migration {
	t.Helper()
	files, err := LoadMigrations("../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Explicit maintenance command only; ordinary test runs never rewrite fixtures.
func TestGenerateLegacyManifest(t *testing.T) {
	if os.Getenv("RAG_TEST_GENERATE_LEGACY") != "1" {
		t.Skip("explicit manifest generation only")
	}
	conn, ctx := legacyTestDatabase(t)
	manifest := legacyManifest{PostgresMajor: 16, Files: map[string]string{}}
	var previous map[string]string
	for _, file := range repositoryMigrations(t) {
		if file.Name > "053_chat_session_history_revision.sql" {
			break
		}
		if _, err := conn.Exec(ctx, string(file.SQL)); err != nil {
			t.Fatalf("%s: %v", file.Name, err)
		}
		manifest.Files[file.Name] = file.SHA256
		if file.Name <= "047_chat_quality_issues.sql" {
			manifest.Baseline = append(manifest.Baseline, file.Name)
		}
		if file.Name == "047_chat_quality_issues.sql" {
			var err error
			previous, err = readCatalog(ctx, conn)
			if err != nil {
				t.Fatal(err)
			}
			manifest.Catalog = previous
			continue
		}
		if file.Name < "048" {
			continue
		}
		next, err := readCatalog(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		delta := catalogDelta{Name: file.Name, Before: map[string]string{}, After: map[string]string{}}
		for key, value := range previous {
			if next[key] != value {
				delta.Before[key] = value
			}
		}
		for key, value := range next {
			if previous[key] != value {
				delta.After[key] = value
			}
		}
		manifest.Deltas = append(manifest.Deltas, delta)
		previous = next
	}
	content, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join("testdata", "legacy-047.json"), append(content, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresLegacyAdoptionAcrossSupportedVersions(t *testing.T) {
	conn, ctx := legacyTestDatabase(t)
	files := repositoryMigrations(t)
	for _, file := range files {
		if _, err := conn.Exec(ctx, string(file.SQL)); err != nil {
			t.Fatalf("%s: %v", file.Name, err)
		}
		if file.Name < "047" {
			continue
		}
		applied, err := InspectLegacy(ctx, conn, files)
		if err != nil {
			t.Fatalf("at %s: %v", file.Name, err)
		}
		var want []string
		for _, f := range files {
			if f.Name <= file.Name {
				want = append(want, f.Name)
			}
		}
		if !reflect.DeepEqual(applied, want) {
			t.Fatalf("at %s applied=%v want=%v", file.Name, applied, want)
		}
	}
	// Non-default vectors must survive adoption. Never rerun historical 002.
	if _, err := conn.Exec(ctx, `ALTER TABLE document_chunks ALTER COLUMN embedding TYPE vector(1024)`); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectLegacy(ctx, conn, files); err != nil {
		t.Fatalf("custom vector dimension: %v", err)
	}
	// A complete latest column cannot disguise missing early integrity metadata.
	if _, err := conn.Exec(ctx, `ALTER TABLE document_chunks DROP CONSTRAINT fk_document_chunks_document_kb`); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectLegacy(ctx, conn, files); err == nil || !strings.Contains(err.Error(), "fk_document_chunks_document_kb") {
		t.Fatalf("missing FK accepted: %v", err)
	}
}

func TestPostgresLegacyRunnerAdoptsAndPreservesData(t *testing.T) {
	for _, version := range []string{"047", "trace-only", "retire-only", "052", "053"} {
		t.Run(version, func(t *testing.T) {
			conn, ctx := legacyTestDatabase(t)
			files := repositoryMigrations(t)
			var applied []string
			for _, file := range files {
				include := file.Name < "048"
				switch version {
				case "trace-only":
					include = include || file.Name == "049_document_job_traceparent.sql"
				case "retire-only":
					include = include || file.Name == "049_retire_personal_chat_features.sql"
				case "052":
					include = file.Name < "053"
				case "053":
					include = true
				}
				if include {
					if _, err := conn.Exec(ctx, string(file.SQL)); err != nil {
						t.Fatalf("%s: %v", file.Name, err)
					}
					applied = append(applied, file.Name)
				}
			}
			user, kb, session, message := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			for _, statement := range []struct {
				sql  string
				args []any
			}{
				{"INSERT INTO users(id,username,password_hash) VALUES($1,'preserved','fixture')", []any{user}},
				{"INSERT INTO knowledge_bases(id,name,owner_id) VALUES($1,'preserved',$2)", []any{kb, user}},
				{"INSERT INTO chat_sessions(id,user_id,knowledge_base_id) VALUES($1,$2,$3)", []any{session, user, kb}},
				{"INSERT INTO chat_messages(id,session_id,role,content) VALUES($1,$2,'user','keep original history')", []any{message, session}},
				{"ALTER TABLE document_chunks ALTER COLUMN embedding TYPE vector(1024)", nil},
			} {
				if _, err := conn.Exec(ctx, statement.sql, statement.args...); err != nil {
					t.Fatal(err)
				}
			}
			if version == "052" || version == "053" {
				if _, err := conn.Exec(ctx, "UPDATE chat_sessions SET context_summary='existing summary',context_summary_until_message_id=$1,context_summary_updated_at=now() WHERE id=$2", message, session); err != nil {
					t.Fatal(err)
				}
			}
			status, err := Run(ctx, conn, files, Options{StatusOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(status.Migrations) != len(files) || count(t, ctx, conn, "SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relname='schema_migrations'") != 0 {
				t.Fatal("status modified legacy database")
			}
			result, err := Run(ctx, conn, files, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Adopted != len(applied) || result.Applied != len(files)-len(applied) {
				t.Fatalf("wrong adoption counts: %+v", result)
			}
			var summary, content, typ string
			if err := conn.QueryRow(ctx, "SELECT context_summary FROM chat_sessions WHERE id=$1", session).Scan(&summary); err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, "SELECT content FROM chat_messages WHERE id=$1", message).Scan(&content); err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, "SELECT format_type(atttypid,atttypmod) FROM pg_attribute WHERE attrelid='document_chunks'::regclass AND attname='embedding'").Scan(&typ); err != nil {
				t.Fatal(err)
			}
			wantSummary := ""
			if version == "053" {
				wantSummary = "existing summary"
			}
			if summary != wantSummary || content != "keep original history" || typ != "vector(1024)" {
				t.Fatalf("data changed: summary=%q history=%q type=%s", summary, content, typ)
			}
			if _, err := conn.Exec(ctx, "UPDATE chat_sessions SET context_summary='new after upgrade' WHERE id=$1", session); err != nil {
				t.Fatal(err)
			}
			again, err := Run(ctx, conn, files, Options{})
			if err != nil || again.Applied != 0 || again.Adopted != 0 {
				t.Fatalf("repeat: %+v %v", again, err)
			}
			if err := conn.QueryRow(ctx, "SELECT context_summary FROM chat_sessions WHERE id=$1", session).Scan(&summary); err != nil || summary != "new after upgrade" {
				t.Fatalf("repeat cleared summary: %s %v", summary, err)
			}
		})
	}
}

func TestPostgresLegacyRejectsDriftWithoutWrites(t *testing.T) {
	conn, ctx := legacyTestDatabase(t)
	files := repositoryMigrations(t)
	for _, file := range files {
		if _, err := conn.Exec(ctx, string(file.SQL)); err != nil {
			t.Fatal(err)
		}
	}
	for _, scenario := range []struct{ name, sql string }{
		{"literal-default", `ALTER TABLE knowledge_bases ALTER COLUMN visibility SET DEFAULT 'public.private'`},
		{"disabled-fk-triggers", `ALTER TABLE document_chunks DISABLE TRIGGER ALL`},
		{"early-index", `DROP INDEX idx_kb_members_user_role`},
		{"foreign-key", `ALTER TABLE document_chunks DROP CONSTRAINT fk_document_chunks_document_kb`},
		{"partial-summary", `ALTER TABLE chat_sessions DROP COLUMN context_summary_updated_at`},
		{"wrong-bm25", `DROP INDEX idx_chunks_content_bm25; CREATE INDEX idx_chunks_content_bm25 ON document_chunks(content)`},
		{"fake-check", `ALTER TABLE chat_messages DROP CONSTRAINT chat_messages_intent_check; ALTER TABLE chat_messages ADD CONSTRAINT chat_messages_intent_check CHECK (true OR intent IN ('general','knowledge_base'))`},
		{"unvalidated-check", `ALTER TABLE chat_messages DROP CONSTRAINT chat_messages_intent_check; ALTER TABLE chat_messages ADD CONSTRAINT chat_messages_intent_check CHECK (intent IS NULL OR intent IN ('conversation','general','knowledge_base')) NOT VALID`},
		{"unexpected-trigger", `CREATE FUNCTION bad_trigger() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'; CREATE TRIGGER unexpected BEFORE UPDATE ON chat_sessions FOR EACH ROW EXECUTE FUNCTION bad_trigger()`},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "BEGIN; "+scenario.sql); err != nil {
				t.Fatal(err)
			}
			before, err := readCatalog(ctx, conn)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = InspectLegacy(ctx, conn, files); err == nil {
				t.Fatal("schema drift accepted")
			}
			after, err := readCatalog(ctx, conn)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatal("inspection modified schema")
			}
			if _, err = conn.Exec(ctx, "ROLLBACK"); err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := conn.Exec(ctx, "ALTER TABLE chat_sessions DROP COLUMN context_summary_updated_at"); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, conn, files, Options{}); err == nil {
		t.Fatal("runner adopted incomplete schema")
	}
	if count(t, ctx, conn, "SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relname='schema_migrations'") != 0 {
		t.Fatal("failed adoption left ledger")
	}
}

func TestPostgresFreshRunnerAppliesAllRepositoryMigrations(t *testing.T) {
	conn, ctx := legacyTestDatabase(t)
	files := repositoryMigrations(t)
	result, err := Run(ctx, conn, files, Options{})
	if err != nil || result.Applied != len(files) || result.Adopted != 0 {
		t.Fatalf("fresh: %+v %v", result, err)
	}
	if got, err := InspectLegacy(ctx, conn, files); err != nil || len(got) != len(files) {
		t.Fatalf("final schema differs from supported schema: %v", err)
	}
	again, err := Run(ctx, conn, files, Options{})
	if err != nil || again.Applied != 0 {
		t.Fatalf("repeat: %+v %v", again, err)
	}
}

func TestPostgresLegacyQuotedSchemaMatchesWithoutChangingLiterals(t *testing.T) {
	conn, ctx := legacyTestDatabase(t)
	if _, err := conn.Exec(ctx, `CREATE SCHEMA "Tenant.Scope"; SET search_path = "Tenant.Scope", public`); err != nil {
		t.Fatal(err)
	}
	files := repositoryMigrations(t)
	for _, file := range files {
		if _, err := conn.Exec(ctx, string(file.SQL)); err != nil {
			t.Fatal(err)
		}
	}
	if applied, err := InspectLegacy(ctx, conn, files); err != nil || len(applied) != len(files) {
		t.Fatalf("quoted schema not recognized: %v", err)
	}
	if _, err := conn.Exec(ctx, `ALTER TABLE knowledge_bases ALTER COLUMN visibility SET DEFAULT 'Tenant.Scope.private'`); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectLegacy(ctx, conn, files); err == nil {
		t.Fatal("quoted schema normalization erased a literal")
	}
}
