package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"kbchat/backend/internal/apperror"
	"kbchat/backend/internal/config"
	"kbchat/backend/internal/dto"
	"kbchat/backend/internal/model"
	"kbchat/backend/internal/repository"
)

func subQueryItem(id, doc string) dto.SearchResultResponse {
	return dto.SearchResultResponse{ChunkID: id, DocumentID: doc, Filename: doc + ".md", Content: "content-" + id}
}

func subQueryIDs(items []dto.SearchResultResponse) []string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ChunkID
	}
	return ids
}

func TestSubQueryRankCoverageAndDiversity(t *testing.T) {
	a, b, c := subQueryItem("a", "shared"), subQueryItem("b", "shared"), subQueryItem("c", "shared")
	d, e := subQueryItem("d", "other"), subQueryItem("e", "third")
	for _, tc := range []struct {
		name      string
		queries   [][]dto.SearchResultResponse
		topK, cap int
		want      []string
	}{
		{"shared first hit does not consume turn", [][]dto.SearchResultResponse{{a, b}, {a, c}}, 2, 0, []string{"a", "c"}},
		{"duplicate within query", [][]dto.SearchResultResponse{{a, a, b}, {a, a, c}}, 5, 0, []string{"a", "c", "b"}},
		{"empty query skipped", [][]dto.SearchResultResponse{nil, {a, b}, nil, {d}}, 2, 1, []string{"a", "d"}},
		{"all empty", [][]dto.SearchResultResponse{nil, nil}, 3, 1, []string{}},
		{"budget smaller than query count", [][]dto.SearchResultResponse{{a}, {d}, {e}}, 2, 1, []string{"a", "d"}},
		{"zero cap disabled", [][]dto.SearchResultResponse{{a, b}, {c, d}}, 4, 0, []string{"a", "c", "b", "d"}},
		{"negative cap disabled", [][]dto.SearchResultResponse{{a, b}, {c, d}}, 4, -1, []string{"a", "c", "b", "d"}},
		{"first representative relaxes cap", [][]dto.SearchResultResponse{{a, d}, {b, c}}, 2, 1, []string{"a", "b"}},
		{"first representative prefers available document", [][]dto.SearchResultResponse{{a, b}, {c, d}}, 2, 1, []string{"a", "d"}},
		{"later rounds preserve skipped hits for backfill", [][]dto.SearchResultResponse{{a, b, e}, {d, c}}, 5, 1, []string{"a", "d", "e", "b", "c"}},
		{"all shared queries finish", [][]dto.SearchResultResponse{{a}, {a}, {a}}, 5, 1, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := make([]*dto.SearchResponse, len(tc.queries))
			for i, items := range tc.queries {
				results[i] = &dto.SearchResponse{Items: items}
			}
			got := mergeSubQueryResults(results, tc.topK, tc.cap)
			if ids := subQueryIDs(got.Items); !reflect.DeepEqual(ids, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, ids)
			}
		})
	}
}

func TestSubQueryRanksIgnoreScoreScalesAndRetrievalMode(t *testing.T) {
	for _, mode := range []string{"reranked", "disabled", "fallback", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			results := []*dto.SearchResponse{
				{Items: []dto.SearchResultResponse{subQueryItem("a", "a"), subQueryItem("extra", "extra")}},
				{Items: []dto.SearchResultResponse{subQueryItem("b", "b")}},
			}
			for q, result := range results {
				for i := range result.Items {
					value := float64(1000 - q*990 - i)
					if mode == "reranked" || (mode == "mixed" && q == 1) {
						result.Items[i].RerankScore = &value
					} else {
						// BM25-only candidates have zero vector score and may
						// have a completely different raw score scale.
						result.Items[i].KeywordScore = &value
					}
				}
				if mode == "fallback" || (mode == "mixed" && q == 0) {
					result.RerankFallback = &dto.RerankFallbackResponse{Used: true, Reason: "provider_unavailable"}
				}
			}
			for revision := 0; revision < 2; revision++ {
				got := mergeSubQueryResults(results, 2, 1)
				if ids := subQueryIDs(got.Items); !reflect.DeepEqual(ids, []string{"a", "b"}) {
					t.Fatalf("scores must not affect query coverage: %v", ids)
				}
				wantFallback := mode == "fallback" || mode == "mixed"
				if (got.RerankFallback != nil && got.RerankFallback.Used) != wantFallback {
					t.Fatalf("fallback lost: %#v", got.RerankFallback)
				}
				for _, result := range results {
					for i := range result.Items {
						item := &result.Items[i]
						if item.RerankScore != nil {
							*item.RerankScore *= -100
						}
						if item.KeywordScore != nil {
							*item.KeywordScore *= -100
						}
						item.VectorScore = float64(i + 90000)
					}
				}
			}
		})
	}
}

func TestSubQueryRepresentativeUsesWholeDTOByRankThenQuery(t *testing.T) {
	first := subQueryItem("shared", "same-doc")
	first.Content, first.KnowledgeBaseName = "first query representation", "first KB"
	score := 1000.0
	first.RerankScore = &score
	second := first
	second.Content, second.KnowledgeBaseName, second.RerankScore = "second query representation", "second KB", nil
	page := 9
	second.PageNumber = &page
	other := subQueryItem("other", "other-doc")
	for _, tc := range []struct {
		name       string
		firstItems []dto.SearchResultResponse
		want       dto.SearchResultResponse
	}{
		{"better local rank overrides raw score", []dto.SearchResultResponse{other, first}, second},
		{"equal rank chooses earlier query", []dto.SearchResultResponse{first, other}, first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeSubQueryResults([]*dto.SearchResponse{{Items: tc.firstItems}, {Items: []dto.SearchResultResponse{second}}}, 2, 0)
			for _, item := range got.Items {
				if item.ChunkID == "shared" {
					if !reflect.DeepEqual(item, tc.want) {
						t.Fatalf("representative was mixed or chosen by score: %#v", item)
					}
					return
				}
			}
			t.Fatal("shared chunk missing")
		})
	}
	// The second query spends the slot, while the third query supplies the
	// lower-rank metadata even though its turn is beyond the remaining budget.
	fallback := &dto.RerankFallbackResponse{Used: true, Reason: "provider_unavailable"}
	got := mergeSubQueryResults([]*dto.SearchResponse{
		{Items: []dto.SearchResultResponse{other}},
		{Items: []dto.SearchResultResponse{other, first}},
		{Items: []dto.SearchResultResponse{second}, RerankFallback: fallback},
	}, 2, 0)
	if !reflect.DeepEqual(got.Items, []dto.SearchResultResponse{other, second}) || got.RerankFallback != fallback {
		t.Fatalf("slot ownership changed metadata or hid fallback: %#v", got)
	}
}

type subQueryRetrievalFixture struct {
	responses map[string]*dto.SearchResponse
	failQuery string
	err       error
	queries   []string
}

func (r *subQueryRetrievalFixture) Search(_ context.Context, _, _ uuid.UUID, req dto.SearchRequest) (*dto.SearchResponse, error) {
	r.queries = append(r.queries, req.Query)
	if req.Query == r.failQuery {
		return nil, r.err
	}
	return r.responses[req.Query], nil
}

func TestSubQuerySingleSearchReturnsOriginalResponse(t *testing.T) {
	original := &dto.SearchResponse{Items: []dto.SearchResultResponse{subQueryItem("a", "same"), subQueryItem("b", "same")}, Debug: &dto.SearchDebugResponse{Query: "one"}}
	retrieval := &subQueryRetrievalFixture{responses: map[string]*dto.SearchResponse{"one": original}}
	svc := &ChatService{cfg: config.Config{RetrievalMaxChunksPerDoc: 1}, retrieval: retrieval}
	got, err := svc.searchSessionWithSubQueries(context.Background(), uuid.New(), &model.ChatSession{}, []string{"one"}, dto.SearchRequest{}, 1)
	if err != nil || got != original || !reflect.DeepEqual(retrieval.queries, []string{"one"}) {
		t.Fatalf("single query changed: %#v, %v", got, err)
	}
}

func TestSubQueryStrictFailureStopsBeforeAnswerForJSONAndStream(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "json", true: "stream"}[stream], func(t *testing.T) {
			db := newChatServiceTestDB(t)
			user := createChatServiceUser(t, db)
			kb := createChatServiceKnowledgeBase(t, db, user.ID)
			session := createChatServiceSession(t, db, user.ID, kb.ID)
			failure := apperror.New(502, "RERANK_FAILED", "rerank failed")
			retrieval := &subQueryRetrievalFixture{responses: map[string]*dto.SearchResponse{"first": {Items: []dto.SearchResultResponse{subQueryItem("a", "a")}}}, failQuery: "second", err: failure}
			provider := &fakeChatProvider{responses: []string{`{"intent":"knowledge_base","standaloneQueries":["first","second","third"]}`}}
			svc := NewChatService(config.Config{RerankTopK: 2}, repository.NewChatRepository(db), repository.NewKnowledgeBaseRepository(db), retrieval, provider)
			req := dto.SendChatMessageRequest{Content: "two questions", ClientRequestID: uuid.NewString()}
			var err error
			sink := &recordedStream{}
			if stream {
				err = svc.SendMessageStream(context.Background(), user.ID, session.ID, req, sink)
			} else {
				_, err = svc.SendMessage(context.Background(), user.ID, session.ID, req)
			}
			if !errors.Is(err, failure) || len(provider.calls) != 1 || !reflect.DeepEqual(retrieval.queries, []string{"first", "second"}) {
				t.Fatalf("strict failure not propagated: %v, calls=%d, queries=%v", err, len(provider.calls), retrieval.queries)
			}
			if len(sink.citations) != 0 || len(sink.deltas) != 0 || len(sink.done) != 0 {
				t.Fatal("strict failure emitted an answer")
			}
			// Existing send paths persist a labelled diagnostic failure row.
			// It must not acquire citations or become a successful answer.
			var stored model.ChatMessage
			if err := db.Where("session_id = ? AND role = ?", session.ID, "assistant").First(&stored).Error; err != nil {
				t.Fatal(err)
			}
			if stored.AnswerStatus == nil || *stored.AnswerStatus != AnswerStatusRetrievalFailed || string(stored.Citations) != "[]" {
				t.Fatalf("failure row was presented as an answer: %#v", stored)
			}
		})
	}
}

func TestSubQueryPromptAndCitationsShareOrderForJSONAndStream(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "json", true: "stream"}[stream], func(t *testing.T) {
			db := newChatServiceTestDB(t)
			user := createChatServiceUser(t, db)
			kb := createChatServiceKnowledgeBase(t, db, user.ID)
			if err := db.Model(&model.KnowledgeBase{}).Where("id = ?", kb.ID).Update("retrieval_config", `{"vectorTopN":30,"rerankTopK":2,"scoreThreshold":0,"enableRerank":true}`).Error; err != nil {
				t.Fatal(err)
			}
			session := createChatServiceSession(t, db, user.ID, kb.ID)
			a, b, extra := subQueryItem(uuid.NewString(), uuid.NewString()), subQueryItem(uuid.NewString(), uuid.NewString()), subQueryItem(uuid.NewString(), uuid.NewString())
			high, low := 1000.0, 0.01
			a.KeywordScore, extra.KeywordScore, b.RerankScore = &high, &high, &low
			fallback := &dto.RerankFallbackResponse{Used: true, Reason: "provider_unavailable"}
			retrieval := &subQueryRetrievalFixture{responses: map[string]*dto.SearchResponse{"first": {Items: []dto.SearchResultResponse{a, extra}, RerankFallback: fallback}, "second": {Items: []dto.SearchResultResponse{b}}}}
			provider := &streamingChatProvider{fakeChatProvider: fakeChatProvider{responses: []string{`{"intent":"knowledge_base","standaloneQueries":["first","second"]}`, "answer [source: 1][source: 2]"}}}
			svc := NewChatService(config.Config{RerankTopK: 2, RetrievalMaxChunksPerDoc: 1}, repository.NewChatRepository(db), repository.NewKnowledgeBaseRepository(db), retrieval, provider)
			req := dto.SendChatMessageRequest{Content: "two questions", ClientRequestID: uuid.NewString()}
			var response *dto.SendChatMessageResponse
			if stream {
				sink := &recordedStream{}
				if err := svc.SendMessageStream(context.Background(), user.ID, session.ID, req, sink); err != nil {
					t.Fatal(err)
				}
				if len(sink.done) != 1 || len(sink.citations) != 1 {
					t.Fatal("missing stream result")
				}
				response = sink.done[0]
				if !reflect.DeepEqual(sink.citations[0], response.Citations) {
					t.Fatal("stream and final citations differ")
				}
			} else {
				var err error
				response, err = svc.SendMessage(context.Background(), user.ID, session.ID, req)
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(response.Citations) != 2 || response.Citations[0].ChunkID != a.ChunkID || response.Citations[1].ChunkID != b.ChunkID {
				t.Fatalf("unfair citation order: %#v", response.Citations)
			}
			if response.Citations[0].RerankScore != nil || response.Citations[1].RerankScore == nil || !reflect.DeepEqual(response.RerankFallback, fallback) {
				t.Fatal("retrieval state changed")
			}
			prompt := provider.calls[1][len(provider.calls[1])-1].Content
			aPos, bPos := strings.Index(prompt, "chunkId: "+a.ChunkID), strings.Index(prompt, "chunkId: "+b.ChunkID)
			if aPos < 0 || bPos <= aPos || strings.Contains(prompt, extra.ChunkID) {
				t.Fatalf("prompt differs from citations: %s", prompt)
			}
		})
	}
}
