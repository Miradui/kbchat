package database

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	tracing "github.com/uptrace/opentelemetry-go-extra/otelgorm"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"kbchat/backend/internal/config"
	"kbchat/backend/internal/model"
)

func Open(cfg config.Config) (*gorm.DB, error) {
	if cfg.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}

	connConfig, err := postgresConnectionConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	sqlDB := stdlib.OpenDB(*connConfig)
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		NowFunc: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) },
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	if err := db.Use(tracing.NewPlugin(tracing.WithoutMetrics(), tracing.WithoutQueryVariables())); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return db, nil
}

func postgresConnectionConfig(dsn string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	// SQL defaults and casts must use the same UTC convention as bound times.
	// PostgreSQL accepts differently cased names; retain only one timezone key.
	for key := range cfg.RuntimeParams {
		if strings.EqualFold(key, "timezone") {
			delete(cfg.RuntimeParams, key)
		}
	}
	cfg.RuntimeParams["timezone"] = "UTC"
	return cfg, nil
}

// EnsureSchema asserts that the database matches the SQL migrations and writes
// nothing.
//
// This is what startup uses. Creating a missing table here would be worse than
// failing: GORM's CreateTable emits a definition without the CHECK constraints,
// foreign keys or cascade rules from 001 and later, and the SQL migration's
// `CREATE TABLE IF NOT EXISTS` then skips the real one forever.
func EnsureSchema(ctx context.Context, db *gorm.DB) error {
	return validateSchema(ctx, db)
}

// AllowAutoMigrate reports whether schema creation was explicitly requested.
//
// It is refused in production so that a stray environment variable cannot turn
// the documented "migrate, then start" order into silent schema drift.
func AllowAutoMigrate(cfg config.Config) bool {
	if !cfg.AllowAutoMigrate {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(cfg.AppEnv), "production")
}

// AutoMigrate creates missing tables from the GORM models and then validates the
// schema. Only for throwaway local databases, and only behind AllowAutoMigrate:
// the tables it creates are not migration-equivalent, and re-running the SQL
// migrations afterwards will not repair them.
func AutoMigrate(ctx context.Context, db *gorm.DB) error {
	if err := db.WithContext(ctx).Exec("CREATE EXTENSION IF NOT EXISTS vector").Error; err != nil {
		return err
	}
	if db.Dialector.Name() == "postgres" {
		if err := db.WithContext(ctx).Exec("CREATE EXTENSION IF NOT EXISTS pg_search").Error; err != nil {
			return err
		}
	}

	for _, item := range autoMigrateModels() {
		if !db.WithContext(ctx).Migrator().HasTable(item) {
			if err := db.WithContext(ctx).Migrator().CreateTable(item); err != nil {
				return err
			}
		}
	}
	if db.Dialector.Name() == "postgres" {
		if err := db.WithContext(ctx).Exec(`CREATE INDEX IF NOT EXISTS idx_chunks_content_bm25 ON document_chunks USING paradedb (id, knowledge_base_id, document_id, (content::pdb.jieba('trim=true', 'search_mode=true', 'remove_long=64')))`).Error; err != nil {
			return err
		}
	}

	return validateSchema(ctx, db)
}

func validateSchema(ctx context.Context, db *gorm.DB) error {
	migrator := db.WithContext(ctx).Migrator()
	if !migrator.HasColumn(&model.DocumentJob{}, "progress") {
		return fmt.Errorf(
			"database schema incompatible: document_jobs missing progress; apply migration 016 (migrations/016_document_job_progress.sql)",
		)
	}
	requiredColumns := []string{"feedback_rating", "feedback_updated_at"}
	missing := make([]string, 0, len(requiredColumns))
	for _, column := range requiredColumns {
		if !migrator.HasColumn(&model.ChatMessage{}, column) {
			missing = append(missing, column)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf(
			"database schema incompatible: chat_messages missing %s; apply migration 014 (migrations/014_chat_message_feedback.sql)",
			strings.Join(missing, ", "),
		)
	}
	cleanupColumns := []string{"storage_path", "retry_count", "next_attempt_at", "locked_at", "lease_token", "last_error", "created_at", "updated_at"}
	missing = missing[:0]
	for _, column := range cleanupColumns {
		if !migrator.HasColumn(&model.StorageCleanupJob{}, column) {
			missing = append(missing, column)
		}
	}
	requiredIndexes := []string{
		"idx_storage_cleanup_jobs_storage_path",
		"idx_storage_cleanup_jobs_next_attempt_at",
		"idx_storage_cleanup_jobs_locked_at",
		"idx_storage_cleanup_jobs_lease_token",
	}
	missingIndexes := make([]string, 0, len(requiredIndexes))
	for _, index := range requiredIndexes {
		if !migrator.HasIndex(&model.StorageCleanupJob{}, index) {
			missingIndexes = append(missingIndexes, index)
		}
	}
	if len(missing) > 0 || len(missingIndexes) > 0 {
		return fmt.Errorf(
			"database schema incompatible: storage_cleanup_jobs missing columns [%s] or indexes [%s]; apply migration 015 (migrations/015_storage_cleanup_jobs.sql)",
			strings.Join(missing, ", "),
			strings.Join(missingIndexes, ", "),
		)
	}
	if !migrator.HasColumn(&model.ChatMessage{}, "feedback_reason") || !migrator.HasColumn(&model.ChatMessage{}, "feedback_comment") {
		return fmt.Errorf("database schema incompatible: chat_messages missing feedback_reason/feedback_comment; apply migration 021 (migrations/021_quality_evaluations.sql)")
	}
	if db.Dialector.Name() == "postgres" {
		for _, required := range []struct {
			model     any
			column    string
			migration string
		}{
			{&model.DocumentJob{}, "traceparent", "049_document_job_traceparent.sql"},
			{&model.DocumentChunk{}, "search_vector", "024_hybrid_search.sql"},
			{&model.User{}, "status", "025_user_status_and_admin.sql"},
			{&model.User{}, "created_by", "025_user_status_and_admin.sql"},
			{&model.KnowledgeBase{}, "answer_config", "027_kb_answer_config.sql"},
			{&model.KnowledgeBase{}, "document_version_policy", "042_document_version_policy.sql"},
			{&model.EvaluationRun{}, "answer_config", "028_evaluation_answer_config.sql"},
			{&model.EvaluationCase{}, "scope", "046_scoped_evaluations.sql"},
			{&model.EvaluationRun{}, "is_private", "046_scoped_evaluations.sql"},
			{&model.ChatQualityIssue{}, "question_key", "047_chat_quality_issues.sql"},
			{&model.Document{}, "embedding_model", "029_document_embedding_identity.sql"},
			{&model.Document{}, "embedding_dimension", "029_document_embedding_identity.sql"},
			{&model.Document{}, "pdf_text_summary", "032_document_pdf_text_summary.sql"},
			{&model.Document{}, "source_path", "038_document_source_path.sql"},
			{&model.Document{}, "table_import", "041_document_table_import.sql"},
			{&model.DocumentUploadReceipt{}, "fingerprint", "040_document_upload_receipts.sql"},
			{&model.DocumentPDFSnapshot{}, "content", "043_document_pdf_ocr.sql"},
			{&model.DocumentPDFCorrection{}, "content", "045_document_pdf_corrections.sql"},
			{&model.ChatSession{}, "scope_mode", "031_chat_automatic_scope.sql"},
			{&model.ChatSession{}, "document_scope", "044_chat_document_scope.sql"},
			{&model.ChatSession{}, "branch_from_session_id", "036_chat_branches.sql"},
			{&model.ChatSession{}, "branch_from_message_id", "036_chat_branches.sql"},
			{&model.ChatSession{}, "history_revision", "053_chat_session_history_revision.sql"},
			{&model.ChatSession{}, "context_summary", "052_chat_session_context_summary.sql"},
			{&model.ChatSession{}, "context_summary_until_message_id", "052_chat_session_context_summary.sql"},
			{&model.ChatSession{}, "context_summary_updated_at", "052_chat_session_context_summary.sql"},
			{&model.ChatBookmark{}, "message_id", "034_chat_bookmarks.sql"},
			{&model.ChatBookmark{}, "user_id", "034_chat_bookmarks.sql"},
			{&model.ChatBookmark{}, "note", "034_chat_bookmarks.sql"},
		} {
			if !migrator.HasColumn(required.model, required.column) {
				return fmt.Errorf("database schema incompatible: missing %s; apply migration %s", required.column, required.migration)
			}
		}
		if !migrator.HasTable(&model.ChatSessionKnowledgeBase{}) {
			return fmt.Errorf("database schema incompatible: missing chat_session_knowledge_bases; apply migration 030_chat_session_knowledge_bases.sql")
		}
		if !migrator.HasTable(&model.ModelUsageRecord{}) {
			return fmt.Errorf("database schema incompatible: missing model_usage_records; apply migration 026_model_usage_records.sql")
		}
		if !migrator.HasTable(&model.ChatBookmark{}) {
			return fmt.Errorf("database schema incompatible: missing chat_bookmarks; apply migration 034_chat_bookmarks.sql")
		}
		var pgSearchVersions []string
		if err := db.WithContext(ctx).Raw("SELECT extversion FROM pg_extension WHERE extname = 'pg_search'").Scan(&pgSearchVersions).Error; err != nil {
			return fmt.Errorf("check pg_search extension: %w", err)
		}
		if len(pgSearchVersions) == 0 {
			return fmt.Errorf("database schema incompatible: missing pg_search extension; use paradedb/paradedb:v0.26.8-pg16 and apply migration 050_paradedb_bm25.sql")
		}
		var bm25IndexCount int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'document_chunks' AND indexname = 'idx_chunks_content_bm25'`).Scan(&bm25IndexCount).Error; err != nil {
			return fmt.Errorf("check idx_chunks_content_bm25 index: %w", err)
		}
		if bm25IndexCount == 0 {
			return fmt.Errorf("database schema incompatible: missing idx_chunks_content_bm25 index; apply migration 050_paradedb_bm25.sql")
		}
		var errorConstraint string
		if err := db.WithContext(ctx).Raw(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
			WHERE conrelid = 'documents'::regclass AND conname = 'documents_error_code_check' AND contype = 'c'`).Scan(&errorConstraint).Error; err != nil {
			return fmt.Errorf("check document error constraint: %w", err)
		}
		if !strings.Contains(errorConstraint, "'table_limit_exceeded'") {
			return fmt.Errorf("database schema incompatible: documents_error_code_check missing table_limit_exceeded; apply migration 039_table_error_code.sql")
		}
		if !strings.Contains(errorConstraint, "'table_import_invalid'") {
			return fmt.Errorf("database schema incompatible: missing table_import_invalid; apply migration 041_document_table_import.sql")
		}
		for _, code := range []string{"pdf_limit_exceeded", "ocr_unavailable", "ocr_timeout", "ocr_failed", "ocr_limit_exceeded"} {
			if !strings.Contains(errorConstraint, "'"+code+"'") {
				return fmt.Errorf("database schema incompatible: missing %s; apply migration 043_document_pdf_ocr.sql", code)
			}
		}
		if !strings.Contains(errorConstraint, "'document_limit_exceeded'") {
			return fmt.Errorf("database schema incompatible: missing document_limit_exceeded; apply migration 051_document_resource_limits.sql")
		}
		// A stale intent constraint is invisible until an answer has already been
		// generated: the write at the end of a general turn is what fails, so it is
		// checked here instead.
		var intentConstraint string
		if err := db.WithContext(ctx).Raw(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
			WHERE conrelid = 'chat_messages'::regclass AND conname = 'chat_messages_intent_check' AND contype = 'c'`).Scan(&intentConstraint).Error; err != nil {
			return fmt.Errorf("check chat message intent constraint: %w", err)
		}
		if !strings.Contains(intentConstraint, "'general'") {
			return fmt.Errorf("database schema incompatible: chat_messages_intent_check missing general; apply migration 048_chat_message_general_intent.sql")
		}
		// These constraints exist only in the SQL migrations. A table created by
		// AutoMigrate omits them, and every later `CREATE TABLE IF NOT EXISTS`
		// keeps that constraint-free version, so startup asserts them instead of
		// letting invalid statuses and roles through unnoticed.
		for _, required := range []struct {
			table      string
			constraint string
			marker     string
			migration  string
		}{
			{"documents", "documents_status_check", "'parsing'", "001_init_schema.sql"},
			{"document_jobs", "document_jobs_status_check", "'pending'", "001_init_schema.sql"},
			{"chat_messages", "chat_messages_role_check", "'assistant'", "001_init_schema.sql"},
			{"knowledge_base_members", "knowledge_base_members_role_check", "'viewer'", "020_member_role_matrix.sql"},
		} {
			var definition string
			if err := db.WithContext(ctx).Raw(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
				WHERE conrelid = to_regclass(?) AND conname = ? AND contype = 'c'`, required.table, required.constraint).Scan(&definition).Error; err != nil {
				return fmt.Errorf("check %s constraint: %w", required.constraint, err)
			}
			if !strings.Contains(definition, required.marker) {
				return fmt.Errorf("database schema incompatible: %s missing %s; reapply migration %s on a table created by the migration, not by AutoMigrate", required.constraint, required.marker, required.migration)
			}
		}
	}
	return validateTimestampSchema(ctx, db)
}

func autoMigrateModels() []any {
	return []any{
		&model.User{},
		&model.KnowledgeBase{},
		&model.KnowledgeBaseCategory{},
		&model.KnowledgeBaseMember{},
		&model.KnowledgeBaseFavorite{},
		&model.KnowledgeBaseViewEvent{},
		&model.Document{},
		&model.DocumentUploadReceipt{},
		&model.DocumentPDFSnapshot{},
		&model.ChatQualityIssue{},
		&model.DocumentPDFCorrection{},
		&model.DocumentJob{},
		&model.StorageCleanupJob{},
		&model.DocumentChunk{},
		&model.ChatSession{},
		&model.ChatSessionKnowledgeBase{},
		&model.ChatMessage{},
		&model.ChatBookmark{},
		&model.EvaluationCase{},
		&model.EvaluationRun{},
		&model.Activity{},
	}
}
