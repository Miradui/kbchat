package retrieval

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"kbchat/backend/internal/config"
	"kbchat/backend/internal/dto"
	"kbchat/backend/internal/model"
	"kbchat/backend/internal/repository"
	"kbchat/backend/internal/rerank"
)

func float64Ptr(v float64) *float64 { return &v }

func TestSelectDiverseTopKCapsPerDocumentAndBackfills(t *testing.T) {
	docA := uuid.New()
	docB := uuid.New()
	docC := uuid.New()

	candidates := []repository.SearchResult{
		{ChunkID: uuid.New(), DocumentID: docA, RerankScore: float64Ptr(0.95)},
		{ChunkID: uuid.New(), DocumentID: docA, RerankScore: float64Ptr(0.92)},
		{ChunkID: uuid.New(), DocumentID: docA, RerankScore: float64Ptr(0.90)},
		{ChunkID: uuid.New(), DocumentID: docA, RerankScore: float64Ptr(0.88)},
		{ChunkID: uuid.New(), DocumentID: docB, RerankScore: float64Ptr(0.85)},
		{ChunkID: uuid.New(), DocumentID: docC, RerankScore: float64Ptr(0.80)},
	}

	selected := selectDiverseTopK(candidates, 4, 2)
	if len(selected) != 4 {
		t.Fatalf("expected 4 results, got %d", len(selected))
	}
	counts := map[uuid.UUID]int{}
	for _, item := range selected {
		counts[item.DocumentID]++
	}
	if counts[docA] != 2 || counts[docB] != 1 || counts[docC] != 1 {
		t.Fatalf("expected diverse cap (docA=2, docB=1, docC=1), got %#v", counts)
	}

	// Single-document pool must backfill remaining slots up to topK.
	singleDoc := candidates[:4]
	backfilled := selectDiverseTopK(singleDoc, 4, 2)
	if len(backfilled) != 4 {
		t.Fatalf("expected single-doc pool to backfill to 4, got %d", len(backfilled))
	}
}

type concurrentChunkStore struct {
	fakeChunkStore
	active    atomic.Int32
	maxActive atomic.Int32
	results   map[uuid.UUID][]repository.SearchResult
}

func (s *concurrentChunkStore) CountVectorSearchable(_ context.Context, kbID uuid.UUID) (int64, error) {
	return int64(len(s.results[kbID])), nil
}

func (s *concurrentChunkStore) SearchByVector(_ context.Context, kbID uuid.UUID, _ []float32, _ int) ([]repository.SearchResult, error) {
	cur := s.active.Add(1)
	for {
		prev := s.maxActive.Load()
		if cur <= prev || s.maxActive.CompareAndSwap(prev, cur) {
			break
		}
	}
	time.Sleep(25 * time.Millisecond)
	s.active.Add(-1)
	return s.results[kbID], nil
}

func TestRecallBasesRunsMultiKBConcurrentlyWithDeterministicOrder(t *testing.T) {
	ctx := context.Background()
	kb1 := &model.KnowledgeBase{ID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), Name: "KB-1"}
	kb2 := &model.KnowledgeBase{ID: uuid.MustParse("00000000-0000-0000-0000-000000000002"), Name: "KB-2"}
	kb3 := &model.KnowledgeBase{ID: uuid.MustParse("00000000-0000-0000-0000-000000000003"), Name: "KB-3"}

	store := &concurrentChunkStore{
		results: map[uuid.UUID][]repository.SearchResult{
			kb1.ID: {{ChunkID: uuid.New(), DocumentID: uuid.New(), Content: "c1", VectorScore: 0.9}},
			kb2.ID: {{ChunkID: uuid.New(), DocumentID: uuid.New(), Content: "c2", VectorScore: 0.85}},
			kb3.ID: {{ChunkID: uuid.New(), DocumentID: uuid.New(), Content: "c3", VectorScore: 0.8}},
		},
	}
	svc := NewService(
		config.Config{VectorTopN: 10, RerankTopK: 5, ScoreThreshold: 0.3, RerankEnabled: false, KeywordSearchEnabled: false},
		store,
		nil,
		nil,
		&rerank.DisabledProvider{},
	)

	res, err := svc.recallBases(ctx, []*model.KnowledgeBase{kb1, kb2, kb3}, []float32{0.1, 0.2}, searchOptions{
		vectorTopN: 10, rerankTopK: 5, scoreThreshold: 0.3, enableRerank: false, enableKeyword: false,
	}, dto.SearchRequest{Query: "test"}, true)
	if err != nil {
		t.Fatalf("recallBases failed: %v", err)
	}
	if store.maxActive.Load() < 2 {
		t.Fatalf("expected concurrent multi-KB vector recall (maxActive >= 2), got %d", store.maxActive.Load())
	}
	if len(res.vectorCandidates) != 3 {
		t.Fatalf("expected 3 vector candidates, got %d", len(res.vectorCandidates))
	}
	if res.vectorCandidates[0].KnowledgeBaseID != kb1.ID ||
		res.vectorCandidates[1].KnowledgeBaseID != kb2.ID ||
		res.vectorCandidates[2].KnowledgeBaseID != kb3.ID {
		t.Fatalf("expected deterministic canonical KB order, got %s, %s, %s",
			res.vectorCandidates[0].KnowledgeBaseID,
			res.vectorCandidates[1].KnowledgeBaseID,
			res.vectorCandidates[2].KnowledgeBaseID,
		)
	}
}
