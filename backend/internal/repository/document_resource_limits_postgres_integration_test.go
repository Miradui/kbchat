package repository

import (
	"os"
	"testing"

	"github.com/google/uuid"
)

func TestPostgresDocumentResourceLimitMigration(t *testing.T) {
	db, _ := newPostgresConcurrencyTestDBs(t)
	if err := db.Exec("ALTER TABLE documents ADD COLUMN error_code VARCHAR(32)").Error; err != nil {
		t.Fatal(err)
	}
	apply := func(name string) {
		t.Helper()
		sql, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(string(sql)).Error; err != nil {
			t.Fatal(err)
		}
	}
	apply("043_document_pdf_ocr.sql")
	oldCodes := []string{"unsupported_type", "corrupt_file", "encoding_invalid", "empty_content", "embedding_failed", "storage_failed", "cancelled", "internal", "table_limit_exceeded", "table_import_invalid", "pdf_limit_exceeded", "ocr_unavailable", "ocr_timeout", "ocr_failed", "ocr_limit_exceeded"}
	for _, code := range oldCodes {
		if err := db.Exec("INSERT INTO documents(id,filename,error_code) VALUES (?, 'old.txt', ?)", uuid.New(), code).Error; err != nil {
			t.Fatal(err)
		}
	}
	id := uuid.New()
	if err := db.Exec("INSERT INTO documents(id,filename) VALUES (?, 'new.txt')", id).Error; err != nil {
		t.Fatal(err)
	}
	apply("051_document_resource_limits.sql")
	apply("051_document_resource_limits.sql")
	for _, code := range append(oldCodes, "document_limit_exceeded") {
		if err := db.Exec("UPDATE documents SET error_code=? WHERE id=?", code, id).Error; err != nil {
			t.Fatalf("supported code %s rejected: %v", code, err)
		}
	}
	if err := db.Exec("UPDATE documents SET error_code=NULL WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE documents SET error_code='unknown_resource_failure' WHERE id=?", id).Error; err == nil {
		t.Fatal("unknown error code accepted")
	}
}
