package retrieval

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"gorm.io/datatypes"
	"kbchat/backend/internal/config"
	"kbchat/backend/internal/dto"
	"kbchat/backend/internal/model"
	"kbchat/backend/internal/repository"
	"kbchat/backend/internal/rerank"
)

func TestAutomaticRecallUsesGlobalBudgetAndCanChangeLibraries(t *testing.T) {
	owner := uuid.New()
	bases := multiBases{}
	chunks := multiChunks{}
	ids := []uuid.UUID{}
	for i := 1; i <= 7; i++ {
		id := uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012d", i))
		ids = append(ids, id)
		bases[id] = &model.KnowledgeBase{ID: id, OwnerID: owner, Name: fmt.Sprintf("库%d", i), RetrievalConfig: datatypes.JSON(`{"vectorTopN":1,"rerankTopK":1,"scoreThreshold":1}`)}
		chunks[id] = &fakeChunkStore{candidates: []repository.SearchResult{searchResult(uuid.New(), float64(i)/10)}}
	}
	embed := &countingEmbedding{}
	rank := &countingRerank{fakeReranker: fakeReranker{results: []rerank.Result{{ID: chunks[ids[6]].candidates[0].ChunkID.String(), Score: .95}}}}
	s := NewService(config.Config{RerankEnabled: true, VectorTopN: 2, RerankTopK: 1}, chunks, bases, embed, rank)
	first, err := s.SearchAutomatic(context.Background(), owner, ids, dto.SearchRequest{Query: "产品问题", Debug: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rank.docs) != 2 || len(first.Items) != 1 || first.Items[0].KnowledgeBaseID != ids[6].String() {
		t.Fatalf("later library omitted or unbounded rerank: %+v %+v", rank.docs, first.Items)
	}
	if embed.calls != 1 || rank.calls != 1 {
		t.Fatalf("expected one embedding/rerank: %d/%d", embed.calls, rank.calls)
	}
	chunks[ids[0]].candidates[0].VectorScore = .99
	rank.results = []rerank.Result{{ID: chunks[ids[0]].candidates[0].ChunkID.String(), Score: .97}}
	second, err := s.SearchAutomatic(context.Background(), owner, ids, dto.SearchRequest{Query: "制度问题"})
	if err != nil || len(second.Items) != 1 || second.Items[0].KnowledgeBaseID != ids[0].String() {
		t.Fatalf("did not change library: %+v %v", second, err)
	}
	if _, err = s.SearchMany(context.Background(), owner, ids, dto.SearchRequest{Query: "manual"}); err == nil {
		t.Fatal("manual cap changed")
	}
	bases[ids[0]].OwnerID = uuid.New()
	if _, err = s.SearchAutomatic(context.Background(), owner, ids, dto.SearchRequest{Query: "unauthorized"}); err == nil || embed.calls != 2 {
		t.Fatal("unauthorized automatic scope reached a model")
	}
}

func TestAutomaticSingleLibraryUsesSystemDefaults(t *testing.T) {
	owner, id := uuid.New(), uuid.New()
	bases := multiBases{id: {ID: id, OwnerID: owner, RetrievalConfig: datatypes.JSON(`{"vectorTopN":1,"rerankTopK":1,"scoreThreshold":1}`)}}
	chunks := multiChunks{id: {candidates: []repository.SearchResult{searchResult(uuid.New(), .8), searchResult(uuid.New(), .7)}}}
	s := NewService(config.Config{VectorTopN: 2, RerankTopK: 2, ScoreThreshold: .1}, chunks, bases, &countingEmbedding{}, nil)
	res, err := s.SearchAutomatic(context.Background(), owner, []uuid.UUID{id}, dto.SearchRequest{Query: "q"})
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("inherited per-library settings: %+v %v", res, err)
	}
}

type crossKBAutomaticChunks struct {
	multiChunks
	crossResults []repository.SearchResult
	crossErr     error
	crossCalls   int
	perBaseCalls int
}

func (c *crossKBAutomaticChunks) SearchByKeyword(ctx context.Context, id uuid.UUID, q string, n int) ([]repository.SearchResult, error) {
	c.perBaseCalls++
	return c.multiChunks.SearchByKeyword(ctx, id, q, n)
}

func (c *crossKBAutomaticChunks) SearchByKeywordAcrossKBs(_ context.Context, _ []uuid.UUID, _ string, _ int) ([]repository.SearchResult, error) {
	c.crossCalls++
	if c.crossErr != nil {
		return nil, c.crossErr
	}
	return c.crossResults, nil
}

func TestAutomaticRecallUsesSingleCrossKBKeywordQueryAndFallsBackOnError(t *testing.T) {
	owner := uuid.New()
	kbA, kbB := uuid.New(), uuid.New()
	vecChunk := searchResult(uuid.New(), .85)
	kwChunk := searchResult(uuid.New(), 0)
	kwScore := 4.25
	kwChunk.KeywordScore = &kwScore
	kwChunk.KnowledgeBaseID = kbB

	bases := multiBases{
		kbA: {ID: kbA, OwnerID: owner, Name: "库A"},
		kbB: {ID: kbB, OwnerID: owner, Name: "库B"},
	}
	store := &crossKBAutomaticChunks{
		multiChunks: multiChunks{
			kbA: {candidates: []repository.SearchResult{vecChunk}},
			kbB: {},
		},
		crossResults: []repository.SearchResult{kwChunk},
	}
	s := NewService(config.Config{VectorTopN: 5, RerankTopK: 5, ScoreThreshold: .3, KeywordSearchEnabled: true}, store, bases, &countingEmbedding{}, nil)
	res, err := s.SearchAutomatic(context.Background(), owner, []uuid.UUID{kbA, kbB}, dto.SearchRequest{Query: "E-4021", Debug: true})
	if err != nil {
		t.Fatal(err)
	}
	if store.crossCalls != 1 || store.perBaseCalls != 0 {
		t.Fatalf("expected 1 cross-KB keyword query and 0 per-base keyword queries, got cross=%d perBase=%d", store.crossCalls, store.perBaseCalls)
	}
	if res.Debug.KeywordStage.Status != "completed" || len(res.Debug.KeywordStage.Items) != 1 || res.Debug.KeywordStage.Items[0].KeywordScore != 4.25 {
		t.Fatalf("unexpected keyword debug stage: %+v", res.Debug.KeywordStage)
	}
	var foundB bool
	for _, item := range res.Items {
		if item.ChunkID == kwChunk.ChunkID.String() {
			foundB = item.KnowledgeBaseName == "库B" && item.KeywordScore != nil && *item.KeywordScore == 4.25
		}
	}
	if !foundB {
		t.Fatalf("expected cross-KB keyword hit with KnowledgeBaseName populated, got %+v", res.Items)
	}

	store.crossErr = errors.New("bm25 unavailable")
	fallbackRes, err := s.SearchAutomatic(context.Background(), owner, []uuid.UUID{kbA, kbB}, dto.SearchRequest{Query: "E-4021", Debug: true})
	if err != nil {
		t.Fatal(err)
	}
	if fallbackRes.Debug.KeywordStage.Status != "failed" || fallbackRes.Debug.FusionStage.Status != "skipped" {
		t.Fatalf("expected fallback to vector-only on cross-KB keyword failure, got %+v", fallbackRes.Debug)
	}
	if len(fallbackRes.Items) != 1 || fallbackRes.Items[0].ChunkID != vecChunk.ChunkID.String() {
		t.Fatalf("expected vector-only fallback items, got %+v", fallbackRes.Items)
	}
}
