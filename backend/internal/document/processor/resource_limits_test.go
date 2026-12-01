package processor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pgvector/pgvector-go"
	"gorm.io/datatypes"
	"kbchat/backend/internal/document/limits"
	"kbchat/backend/internal/document/parser"
	"kbchat/backend/internal/document/splitter"
	"kbchat/backend/internal/model"
)

type budgetEmbedder struct {
	calls  int
	vector []float32
	err    error
	cancel context.CancelFunc
}

func (e *budgetEmbedder) EmbedTexts(_ context.Context, texts []string) ([][]float32, error) {
	e.calls++
	if e.cancel != nil {
		e.cancel()
	}
	if e.err != nil {
		return nil, e.err
	}
	result := make([][]float32, len(texts))
	for i := range result {
		result[i] = e.vector
	}
	return result, nil
}
func budgetDocument(count int) parser.ParsedDocument {
	d := parser.ParsedDocument{FileType: "txt", Segments: make([]parser.Segment, count)}
	for i := range d.Segments {
		d.Segments[i].Content = "new content"
	}
	return d
}
func preserveBudgetPublication(t *testing.T, f processorTestFixture) func() {
	t.Helper()
	row := model.DocumentChunk{DocumentID: f.document.ID, KnowledgeBaseID: f.document.KnowledgeBaseID, ChunkIndex: 0, Content: "old published content", Embedding: pgvector.NewVector([]float32{1})}
	if err := f.chunks.CreateBatch(context.Background(), []model.DocumentChunk{row}); err != nil {
		t.Fatal(err)
	}
	old := datatypes.JSON(`{"version":1,"totalPages":1,"pages":[{"pageNumber":1,"content":"old published content"}]}`)
	if err := f.db.Create(&model.DocumentPDFSnapshot{DocumentID: f.document.ID, Content: old}).Error; err != nil {
		t.Fatal(err)
	}
	before, err := f.chunks.ListByDocument(context.Background(), f.document.ID)
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		after, err := f.chunks.ListByDocument(context.Background(), f.document.ID)
		if err != nil || len(after) != 1 || after[0].ID != before[0].ID || after[0].Content != before[0].Content {
			t.Fatalf("changed prior chunks: %v", err)
		}
		snapshot, err := f.documents.PDFSnapshot(context.Background(), f.document.ID)
		if err != nil || string(snapshot) != string(old) {
			t.Fatalf("changed prior snapshot: %v", err)
		}
	}
}
func TestProcessKnownResourceLimitsPreventEmbedding(t *testing.T) {
	page := 1
	snapshot := parser.ParsedDocument{FileType: "pdf", PDFTextSummary: &parser.PDFTextSummary{TotalPages: 1, TextPages: 1}, Segments: []parser.Segment{{Content: strings.Repeat("<", parser.MaxPDFSnapshotBytes/6+1), PageNumber: &page}}}
	tests := []struct {
		name      string
		document  parser.ParsedDocument
		dimension int
		want      error
	}{
		{"text", parser.ParsedDocument{FileType: "txt", Segments: []parser.Segment{{Content: strings.Repeat("a", limits.MaxTextBytes+1)}}}, 0, limits.ErrExceeded},
		{"chunks", budgetDocument(limits.MaxChunks + 1), 0, limits.ErrExceeded},
		{"configured vectors", budgetDocument(2), limits.MaxVectorBytes/8 + 1, limits.ErrExceeded},
		{"zero vector chunk budget", budgetDocument(1), limits.MaxVectorBytes/4 + 1, limits.ErrExceeded},
		{"integer overflow dimension", budgetDocument(1), int(^uint(0) >> 1), limits.ErrExceeded},
		{"escaped snapshot", snapshot, 0, parser.ErrPDFLimit},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newProcessorTestFixture(t, tc.document.FileType)
			assertPreserved := preserveBudgetPublication(t, f)
			e := &budgetEmbedder{vector: []float32{1}}
			p := New(f.documents, f.chunks, structuredParser{document: tc.document}, splitter.New(100, 10), e)
			p.SetEmbeddingIdentity("test", tc.dimension)
			err := p.Process(context.Background(), &f.job)
			if !errors.Is(err, tc.want) || !IsPermanent(err) {
				t.Fatalf("expected permanent resource failure %v, got %v", tc.want, err)
			}
			if e.calls != 0 {
				t.Fatalf("known resource limit called embedder %d times", e.calls)
			}
			assertPreserved()
		})
	}
}
func TestProcessConfiguredVectorBudgetAllowsEquality(t *testing.T) {
	f := newProcessorTestFixture(t, "txt")
	e := &budgetEmbedder{err: errors.New("stop after accepted preflight")}
	p := New(f.documents, f.chunks, structuredParser{document: budgetDocument(2)}, splitter.New(100, 10), e)
	p.SetEmbeddingIdentity("test", limits.MaxVectorBytes/8)
	if err := p.Process(context.Background(), &f.job); !errors.Is(err, ErrEmbeddingFailed) || e.calls != 1 {
		t.Fatalf("exact vector budget rejected before provider: calls=%d err=%v", e.calls, err)
	}
}
func TestProcessActualVectorBudgetAccumulatesAcrossBatches(t *testing.T) {
	f := newProcessorTestFixture(t, "txt")
	assertPreserved := preserveBudgetPublication(t, f)
	// A shared backing slice keeps the fixture small; accounting is per returned vector.
	e := &budgetEmbedder{vector: make([]float32, limits.MaxVectorBytes/4/embeddingBatchSize)}
	p := New(f.documents, f.chunks, structuredParser{document: budgetDocument(embeddingBatchSize + 1)}, splitter.New(100, 10), e)
	if err := p.Process(context.Background(), &f.job); !errors.Is(err, limits.ErrExceeded) {
		t.Fatalf("actual vectors exceeded budget without rejection: %v", err)
	}
	if e.calls != 2 {
		t.Fatalf("exact first-batch budget must pass, got calls=%d", e.calls)
	}
	assertPreserved()
}
func TestProcessResourceLimitCancellationTakesPriority(t *testing.T) {
	for _, providerError := range []bool{false, true} {
		t.Run(fmt.Sprint(providerError), func(t *testing.T) {
			f := newProcessorTestFixture(t, "txt")
			assertPreserved := preserveBudgetPublication(t, f)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e := &budgetEmbedder{vector: make([]float32, limits.MaxVectorBytes/4+1), cancel: cancel}
			if providerError {
				e.err = limits.ErrExceeded
			}
			p := New(f.documents, f.chunks, structuredParser{document: budgetDocument(1)}, splitter.New(100, 10), e)
			err := p.Process(ctx, &f.job)
			if !errors.Is(err, context.Canceled) || ClassifyError(err) != ErrorCodeCancelled || IsPermanent(err) {
				t.Fatalf("cancellation lost priority: %v", err)
			}
			assertPreserved()
		})
	}
}
