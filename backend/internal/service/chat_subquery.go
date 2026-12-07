package service

import "kbchat/backend/internal/dto"

// mergeSubQueryResults uses only the ordering of each already filtered search
// result. Scores belong to their original query and must never compete here.
func mergeSubQueryResults(results []*dto.SearchResponse, topK, maxPerDoc int) *dto.SearchResponse {
	merged := &dto.SearchResponse{Items: []dto.SearchResultResponse{}}
	queries := make([][]string, len(results))
	representatives := make(map[string]dto.SearchResultResponse)
	ranks := make(map[string]int)
	for queryIndex, result := range results {
		if result.RerankFallback != nil && (merged.RerankFallback == nil || !merged.RerankFallback.Used) {
			merged.RerankFallback = result.RerankFallback
		}
		seen := make(map[string]bool, len(result.Items))
		for rank, item := range result.Items {
			if seen[item.ChunkID] {
				continue
			}
			seen[item.ChunkID] = true
			queries[queryIndex] = append(queries[queryIndex], item.ChunkID)
			// Iteration order resolves equal local ranks by query index. Keep
			// the complete DTO; nullable scores and source metadata stay together.
			if previousRank, exists := ranks[item.ChunkID]; !exists || rank < previousRank {
				representatives[item.ChunkID] = item
				ranks[item.ChunkID] = rank
			}
		}
	}

	selected := make(map[string]bool, len(representatives))
	docCounts := make(map[string]int)
	pick := func(query []string, enforceCap bool) bool {
		if len(merged.Items) >= topK {
			return false
		}
		for _, chunkID := range query {
			if selected[chunkID] {
				continue
			}
			item := representatives[chunkID]
			if enforceCap && maxPerDoc > 0 && item.DocumentID != "" && docCounts[item.DocumentID] >= maxPerDoc {
				continue
			}
			selected[chunkID] = true
			docCounts[item.DocumentID]++
			merged.Items = append(merged.Items, item)
			return true
		}
		return false
	}

	// Give each query a distinct first representative where possible. Shared
	// chunks do not spend another query's turn. Only this first turn may relax
	// the cap early, when all of that query's remaining candidates conflict.
	for _, query := range queries {
		if !pick(query, true) {
			pick(query, false)
		}
	}
	// Fill subsequent rounds under the global cap, then backfill in the same
	// local rank order. Cap-skipped candidates remain available for backfill.
	for _, enforceCap := range []bool{true, false} {
		for len(merged.Items) < topK {
			progress := false
			for _, query := range queries {
				if pick(query, enforceCap) {
					progress = true
				}
			}
			if !progress {
				break
			}
		}
	}
	return merged
}
