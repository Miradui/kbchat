package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"kbchat/backend/internal/document/lexer"
	"kbchat/backend/internal/model"
)

// Keyword recall needs real ParadeDB pg_search BM25 semantics, which SQLite
// fixtures cannot provide, so this runs on the isolated-schema PostgreSQL
// harness.
func TestPostgresSearchByKeywordBM25RanksIDFShortChunksAndScopesCleanly(t *testing.T) {
	db := newPostgresVectorTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, statement := range []string{
		`CREATE TABLE knowledge_bases (id UUID PRIMARY KEY, name TEXT, document_version_policy VARCHAR(16) NOT NULL DEFAULT 'all', deleted_at TIMESTAMPTZ)`,
		`CREATE TABLE documents (id UUID PRIMARY KEY, knowledge_base_id UUID NOT NULL, filename TEXT, status TEXT, superseded_by_id UUID, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ, deleted_at TIMESTAMPTZ)`,
		`CREATE TABLE document_chunks (
			id UUID PRIMARY KEY,
			document_id UUID NOT NULL,
			knowledge_base_id UUID NOT NULL,
			chunk_index INT NOT NULL,
			content TEXT NOT NULL,
			page_number INT,
			metadata JSONB,
			search_vector tsvector
		)`,
		`CREATE INDEX idx_chunks_search_vector ON document_chunks USING gin (search_vector)`,
		`CREATE INDEX idx_chunks_content_bm25 ON document_chunks USING paradedb (id, knowledge_base_id, document_id, (content::pdb.jieba('trim=true', 'search_mode=true', 'remove_long=64')))`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("prepare chunks table: %v", err)
		}
	}

	kbA, kbB, kbUnauth := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{kbA, kbB, kbUnauth} {
		if err := db.Exec("INSERT INTO knowledge_bases (id, name) VALUES (?, 'keyword')", id).Error; err != nil {
			t.Fatal(err)
		}
	}
	docA, docB, docDeleted, docUnauth := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	now := time.Now()
	for _, document := range []struct {
		id      uuid.UUID
		kb      uuid.UUID
		deleted *time.Time
	}{
		{id: docA, kb: kbA},
		{id: docDeleted, kb: kbA, deleted: &now},
		{id: docB, kb: kbB},
		{id: docUnauth, kb: kbUnauth},
	} {
		if err := db.Exec(
			`INSERT INTO documents (id, knowledge_base_id, filename, status, created_at, updated_at, deleted_at) VALUES (?, ?, ?, 'completed', ?, ?, ?)`,
			document.id, document.kb, document.id.String()+".md", now, now, document.deleted,
		).Error; err != nil {
			t.Fatalf("insert document: %v", err)
		}
	}

	insertChunk := func(id, documentID, kbID uuid.UUID, index int, content string) {
		vector := lexer.TSVector(lexer.Tokenize(content))
		if err := db.Exec(
			`INSERT INTO document_chunks (id, document_id, knowledge_base_id, chunk_index, content, search_vector) VALUES (?, ?, ?, ?, ?, ?::tsvector)`,
			id, documentID, kbID, index, content, vector,
		).Error; err != nil {
			t.Fatalf("insert chunk: %v", err)
		}
	}

	// 50 high-scoring soft-deleted chunks must not push live chunks out of LIMIT 5.
	for i := 0; i < 50; i++ {
		insertChunk(uuid.New(), docDeleted, kbA, i, "退款 E-4021 退款 E-4021 退款 E-4021 签名配置")
	}

	exact, partial, bloated, unrelated, otherKB, unauthChunk := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	insertChunk(exact, docA, kbA, 0, "退款接口返回错误码 E-4021 时，需要检查签名配置。")
	insertChunk(partial, docA, kbA, 1, "退款流程说明：提交申请后等待审核。")
	insertChunk(bloated, docA, kbA, 2, "退款流程补充说明："+strings.Repeat("这里是与错误无关的常规背景介绍与长篇大论描述内容。", 18))
	insertChunk(unrelated, docA, kbA, 3, "公司年度假期安排与调休规则。")
	insertChunk(otherKB, docB, kbB, 0, "另一知识库的错误码 E-4021 退款排查指南。")
	insertChunk(unauthChunk, docUnauth, kbUnauth, 0, "未授权知识库的 E-4021 退款故障。")

	repo := NewChunkRepository(db)
	if info := repo.PgSearch(ctx); info.Version == "" {
		t.Fatal("expected PgSearch(ctx) to report installed pg_search version")
	}

	results, err := repo.SearchByKeyword(ctx, kbA, "退款 E-4021", 5)
	if err != nil {
		t.Fatalf("keyword search: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 live matching chunks (not truncated by 50 deleted chunks), got %d: %#v", len(results), results)
	}
	if results[0].ChunkID != exact {
		t.Fatalf("expected rare code + CJK match first, got %s", results[0].ChunkID)
	}
	if results[1].ChunkID != partial || results[2].ChunkID != bloated {
		t.Fatalf("expected shorter chunk (%s) to beat bloated chunk (%s), got [%s, %s]", partial, bloated, results[1].ChunkID, results[2].ChunkID)
	}
	for _, result := range results {
		if result.KeywordScore == nil || *result.KeywordScore <= 0 {
			t.Fatalf("expected positive raw BM25 keyword score, got %#v", result.KeywordScore)
		}
		if result.VectorScore != 0 {
			t.Fatalf("expected zero vector score from the keyword stage, got %v", result.VectorScore)
		}
		if result.Filename == "" {
			t.Fatal("expected the document filename to be joined in")
		}
	}
	if *results[0].KeywordScore <= *results[1].KeywordScore || *results[1].KeywordScore <= *results[2].KeywordScore {
		t.Fatalf("expected strictly descending BM25 scores, got %v, %v, %v", *results[0].KeywordScore, *results[1].KeywordScore, *results[2].KeywordScore)
	}

	// IDF check: rare term "E-4021" matched once must outscore repeated common term "退款".
	insertChunk(uuid.New(), docA, kbA, 4, "退款 退款 退款 退款 退款 常规流程")
	idfResults, err := repo.SearchByKeyword(ctx, kbA, "退款 E-4021", 5)
	if err != nil {
		t.Fatalf("IDF keyword search: %v", err)
	}
	if len(idfResults) == 0 || idfResults[0].ChunkID != exact {
		t.Fatalf("expected rare-term match (%s) to beat repeated common term, got %#v", exact, idfResults)
	}

	// Punctuation-only queries must match nothing and never hit ParadeDB punctuation tokens.
	punctOnly, err := repo.SearchByKeyword(ctx, kbA, "。。。!@#()\":*+-", 10)
	if err != nil {
		t.Fatalf("punctuation-only keyword search: %v", err)
	}
	if len(punctOnly) != 0 {
		t.Fatalf("expected 0 results for punctuation-only query, got %#v", punctOnly)
	}

	// Cross-KB automatic BM25 query must return authorized live chunks across kbA and kbB only.
	across, err := repo.SearchByKeywordAcrossKBs(ctx, []uuid.UUID{kbA, kbB}, "E-4021", 10)
	if err != nil {
		t.Fatalf("cross-KB keyword search: %v", err)
	}
	seenIDs := map[uuid.UUID]bool{}
	for _, r := range across {
		seenIDs[r.ChunkID] = true
		if r.KnowledgeBaseID == kbUnauth || r.ChunkID == unauthChunk {
			t.Fatalf("unauthorized KB leaked into cross-KB search: %#v", r)
		}
	}
	if !seenIDs[exact] || !seenIDs[otherKB] {
		t.Fatalf("expected cross-KB search to return hits from both kbA (%s) and kbB (%s), got %#v", exact, otherKB, across)
	}

	// Legacy search_vector backfill still functions safely during the transition period.
	if err := db.Model(&model.DocumentChunk{}).Where("1 = 1").UpdateColumn("search_vector", gorm.Expr("NULL")).Error; err != nil {
		t.Fatalf("clear search vectors: %v", err)
	}
	done, err := repo.ReindexKeywords(ctx, 20, nil)
	if err != nil || done != 57 {
		t.Fatalf("reindex keywords: done=%d err=%v", done, err)
	}
}
