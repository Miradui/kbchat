package service

import (
	"context"
	"sort"

	"github.com/google/uuid"
	"kbchat/backend/internal/access"
	"kbchat/backend/internal/apperror"
	"kbchat/backend/internal/dto"
	"kbchat/backend/internal/model"
)

type multiChatRetrievalService interface {
	SearchMany(context.Context, uuid.UUID, []uuid.UUID, dto.SearchRequest) (*dto.SearchResponse, error)
}

type automaticChatRetrievalService interface {
	SearchAutomatic(context.Context, uuid.UUID, []uuid.UUID, dto.SearchRequest) (*dto.SearchResponse, error)
}

func chatScopeMode(session *model.ChatSession) string {
	if session.IsAutomatic() {
		return model.ChatScopeAuto
	}
	return model.ChatScopeManual
}

func (s *ChatService) searchAutomaticSession(ctx context.Context, userID uuid.UUID, session *model.ChatSession, req dto.SearchRequest) (*dto.SearchResponse, error) {
	automatic, ok := s.retrieval.(automaticChatRetrievalService)
	if !ok {
		return nil, apperror.New(500, "INTERNAL_ERROR", "automatic retrieval is not configured")
	}
	bases, err := s.knowledgeBases.ListChatKnowledgeBases(ctx, userID)
	if err != nil {
		return nil, apperror.Internal(err)
	}
	ids := make([]uuid.UUID, 0, len(bases))
	allowed := make(map[uuid.UUID]model.KnowledgeBase, len(bases))
	for _, kb := range bases {
		ids = append(ids, kb.ID)
		allowed[kb.ID] = kb
	}
	if len(ids) == 0 {
		return nil, apperror.NotFound("RESOURCE_NOT_FOUND", "resource not found")
	}
	res, err := automatic.SearchAutomatic(ctx, userID, ids, req)
	if err != nil {
		return nil, err
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range session.KnowledgeBaseIDs() {
		seen[id] = true
	}
	links := []model.ChatSessionKnowledgeBase{}
	for _, item := range res.Items {
		id, err := uuid.Parse(item.KnowledgeBaseID)
		kb, exists := allowed[id]
		if err != nil || !exists {
			return nil, apperror.New(500, "INTERNAL_ERROR", "retrieval returned a base outside the authorized scope")
		}
		if _, err := s.authorizeKnowledgeBase(ctx, userID, id, access.CapChatUse); err != nil {
			return nil, apperror.NotFound("RESOURCE_NOT_FOUND", "resource not found")
		}
		if !seen[id] {
			links = append(links, model.ChatSessionKnowledgeBase{SessionID: session.ID, KnowledgeBaseID: id, KnowledgeBase: kb})
			seen[id] = true
		}
	}
	if session.ID != uuid.Nil {
		if err := s.chats.AddSessionKnowledgeBases(ctx, session, links); err != nil {
			return nil, chatWriteError(err)
		}
	}
	session.KnowledgeBaseLinks = append(session.KnowledgeBaseLinks, links...)
	return res, nil
}

func (s *ChatService) searchSession(ctx context.Context, userID uuid.UUID, session *model.ChatSession, req dto.SearchRequest) (*dto.SearchResponse, error) {
	var err error
	req.DocumentIDs, err = s.validateSessionDocuments(ctx, session)
	if err != nil {
		return nil, err
	}
	if session.IsAutomatic() {
		return s.searchAutomaticSession(ctx, userID, session, req)
	}
	if len(session.KnowledgeBaseLinks) == 0 {
		return s.retrieval.Search(ctx, userID, session.KnowledgeBaseID, req)
	}
	multi, ok := s.retrieval.(multiChatRetrievalService)
	if !ok {
		return nil, apperror.New(500, "INTERNAL_ERROR", "multi-base retrieval is not configured")
	}
	return multi.SearchMany(ctx, userID, session.KnowledgeBaseIDs(), req)
}

// searchSessionWithSubQueries executes one or more decomposed sub-queries
// against the session scope. Single-query turns call searchSession directly
// with zero overhead; multi-query turns deduplicate chunks by ChunkID keeping
// the best score, then apply per-document diversity capping and TopK truncation.
func (s *ChatService) searchSessionWithSubQueries(
	ctx context.Context,
	userID uuid.UUID,
	session *model.ChatSession,
	queries []string,
	baseReq dto.SearchRequest,
	topK int,
) (*dto.SearchResponse, error) {
	if len(queries) <= 1 {
		if len(queries) == 1 {
			baseReq.Query = queries[0]
		}
		return s.searchSession(ctx, userID, session, baseReq)
	}

	bestByChunk := make(map[string]dto.SearchResultResponse)
	var mergedFallback *dto.RerankFallbackResponse
	for _, query := range queries {
		subReq := baseReq
		subReq.Query = query
		res, err := s.searchSession(ctx, userID, session, subReq)
		if err != nil {
			return nil, err
		}
		if res.RerankFallback != nil && mergedFallback == nil {
			mergedFallback = res.RerankFallback
		}
		for _, item := range res.Items {
			existing, ok := bestByChunk[item.ChunkID]
			if !ok || searchResultScore(item) > searchResultScore(existing) {
				bestByChunk[item.ChunkID] = item
			}
		}
	}

	merged := make([]dto.SearchResultResponse, 0, len(bestByChunk))
	for _, item := range bestByChunk {
		merged = append(merged, item)
	}
	sort.Slice(merged, func(i, j int) bool {
		si, sj := searchResultScore(merged[i]), searchResultScore(merged[j])
		if si != sj {
			return si > sj
		}
		return merged[i].ChunkID < merged[j].ChunkID
	})

	if topK <= 0 {
		topK = s.cfg.RerankTopK
		if topK <= 0 {
			topK = 5
		}
	}
	merged = selectDiverseDTOItems(merged, topK, s.cfg.RetrievalMaxChunksPerDoc)
	return &dto.SearchResponse{
		Items:          merged,
		RerankFallback: mergedFallback,
	}, nil
}

func searchResultScore(item dto.SearchResultResponse) float64 {
	if item.RerankScore != nil {
		return *item.RerankScore
	}
	if item.VectorScore > 0 {
		return item.VectorScore
	}
	if item.KeywordScore != nil {
		return *item.KeywordScore
	}
	return 0
}

func selectDiverseDTOItems(items []dto.SearchResultResponse, topK, maxPerDoc int) []dto.SearchResultResponse {
	if topK <= 0 || len(items) == 0 {
		return items
	}
	if maxPerDoc <= 0 || len(items) <= topK {
		if len(items) > topK {
			return items[:topK]
		}
		return items
	}
	selected := make([]dto.SearchResultResponse, 0, topK)
	overflow := make([]dto.SearchResultResponse, 0, len(items))
	docCounts := make(map[string]int, len(items))
	for _, item := range items {
		if item.DocumentID != "" && docCounts[item.DocumentID] >= maxPerDoc {
			overflow = append(overflow, item)
			continue
		}
		if item.DocumentID != "" {
			docCounts[item.DocumentID]++
		}
		selected = append(selected, item)
		if len(selected) == topK {
			return selected
		}
	}
	for _, item := range overflow {
		selected = append(selected, item)
		if len(selected) == topK {
			break
		}
	}
	return selected
}
