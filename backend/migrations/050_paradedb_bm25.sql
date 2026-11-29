-- BM25 keyword retrieval powered by ParadeDB pg_search.
--
-- Requires PostgreSQL with shared_preload_libraries including 'pg_search'
-- (e.g. paradedb/paradedb:v0.26.8-pg16) and the vector extension installed.
-- Indexes document_chunks.content directly with Jieba search-mode tokenization,
-- alongside id, knowledge_base_id and document_id for predicate pushdown.
-- Existing search_vector column is retained for transition/rollback safety.
--
-- Re-runnable. Building the BM25 index scans document_chunks; on large tables
-- raise -timeout on cmd/migrate.

CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_search;

CREATE INDEX IF NOT EXISTS idx_chunks_content_bm25
ON document_chunks
USING paradedb (
    id,
    knowledge_base_id,
    document_id,
    (content::pdb.jieba('trim=true', 'search_mode=true', 'remove_long=64'))
);
