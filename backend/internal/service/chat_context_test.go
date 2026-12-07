package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	chatcore "kbchat/backend/internal/chat"
	"kbchat/backend/internal/config"
	"kbchat/backend/internal/dto"
	"kbchat/backend/internal/model"
	"kbchat/backend/internal/repository"
)

type scriptedChatProvider struct {
	mu        sync.Mutex
	calls     [][]chatcore.Message
	models    []string
	responder func(callIndex int, messages []chatcore.Message) (string, error)
}

func (p *scriptedChatProvider) Chat(_ context.Context, messages []chatcore.Message) (string, error) {
	out, _, err := p.ChatWithOptions(context.Background(), messages, chatcore.Options{})
	return out, err
}

func (p *scriptedChatProvider) ChatWithUsage(ctx context.Context, messages []chatcore.Message) (string, chatcore.Usage, error) {
	return p.ChatWithOptions(ctx, messages, chatcore.Options{})
}

func (p *scriptedChatProvider) ChatWithOptions(_ context.Context, messages []chatcore.Message, options chatcore.Options) (string, chatcore.Usage, error) {
	copied := append([]chatcore.Message(nil), messages...)
	p.mu.Lock()
	idx := len(p.calls)
	p.calls = append(p.calls, copied)
	p.models = append(p.models, options.Model)
	p.mu.Unlock()
	out, err := p.responder(idx, copied)
	return out, chatcore.Usage{Model: options.Model, PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, Reported: true}, err
}

func TestTrimContentToTokenBudgetPreservesHeadAndTail(t *testing.T) {
	original := "开头关键主题说明：" + strings.Repeat("中间冗余日志内容", 120) + "结尾最终结论。"
	trimmed := trimContentToTokenBudget(original, 80)

	if !strings.HasPrefix(trimmed, "开头关键主题说明") {
		t.Fatalf("expected head preserved, got: %s", trimmed)
	}
	if !strings.HasSuffix(trimmed, "结尾最终结论。") {
		t.Fatalf("expected tail preserved, got: %s", trimmed)
	}
	if !strings.Contains(trimmed, "已省略中间内容") {
		t.Fatalf("expected ellipsis marker, got: %s", trimmed)
	}
	if got := estimateChatTokens(trimmed); got > 80 {
		t.Fatalf("expected trimmed tokens <= 80, got %d", got)
	}
}

func TestSelectHistoryWindowEnforcesTokenBudgetAndReturnsOverflow(t *testing.T) {
	history := make([]model.ChatMessage, 0, 8)
	for i := 0; i < 8; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		history = append(history, model.ChatMessage{
			ID:      uuid.New(),
			Role:    role,
			Content: fmt.Sprintf("第%d条：%s", i, strings.Repeat("历史正文", 25)),
		})
	}

	recent, overflow := selectHistoryWindow(history, 10, 260, 200)
	if len(recent) == 0 || len(overflow) == 0 {
		t.Fatalf("expected split between recent (%d) and overflow (%d)", len(recent), len(overflow))
	}
	if len(recent)+len(overflow) != len(history) {
		t.Fatalf("expected all valid messages accounted for, got %d + %d != %d", len(recent), len(overflow), len(history))
	}
	if !strings.HasPrefix(recent[len(recent)-1].Content, "第7条：") {
		t.Fatalf("expected newest message kept last in recent window, got: %s", recent[len(recent)-1].Content)
	}
	if !strings.HasPrefix(overflow[0].Content, "第0条：") {
		t.Fatalf("expected oldest message in overflow, got: %s", overflow[0].Content)
	}
}

func TestBuildAnswerMessagesWithContextPrioritizesRetrievedChunksOverHistory(t *testing.T) {
	history := []model.ChatMessage{
		{ID: uuid.New(), Role: "user", Content: "早期问题：" + strings.Repeat("背景", 150)},
		{ID: uuid.New(), Role: "assistant", Content: "早期回答：" + strings.Repeat("细节", 150)},
	}
	chunkText := "核心制度条文：" + strings.Repeat("重要条款内容", 80)
	items := []dto.SearchResultResponse{{
		DocumentID: uuid.NewString(),
		ChunkID:    uuid.NewString(),
		Filename:   "policy.md",
		Content:    chunkText,
	}}
	// Tight total context budget so chunks + system consume everything.
	budget := chatContextBudget{
		HistoryLimit:       10,
		HistoryTokenBudget: 1200,
		ContextTokenBudget: estimateChatTokens(systemPrompt()) + estimateChatTokens(buildRAGPrompt("条款是什么？", items)),
	}

	messages := buildAnswerMessagesWithContext(
		"条款是什么？",
		items,
		history,
		budget,
		dto.AnswerConfig{AnswerLanguage: "auto"},
		"早期摘要内容",
	)
	lastUser := messages[len(messages)-1].Content
	if !strings.Contains(lastUser, chunkText) {
		t.Fatalf("expected retrieved chunk preserved completely even under tight context budget")
	}
	if len(messages) != 2 {
		t.Fatalf("expected history dropped when chunks fill total context budget, got %d messages", len(messages))
	}
}

func TestIntentClassificationUsesTighterHistoryBudgetAndSummary(t *testing.T) {
	history := make([]model.ChatMessage, 0, 10)
	for i := 0; i < 10; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		history = append(history, model.ChatMessage{
			ID:      uuid.New(),
			Role:    role,
			Content: fmt.Sprintf("消息%d：%s", i, strings.Repeat("超长回答正文", 80)),
		})
	}

	messages := buildIntentClassificationMessagesWithContext(
		"刚才说的第二个方案怎么配？",
		history,
		chatContextBudget{
			HistoryLimit:             10,
			IntentHistoryTokenBudget: 700,
		},
		intentKnowledgeBaseScope{},
		"用户正在排查 K8s Ingress 超时问题，已讨论方案一与方案二。",
	)
	if !strings.Contains(messages[0].Content, "早期对话摘要数据") || !strings.Contains(messages[0].Content, "K8s Ingress 超时问题") {
		t.Fatalf("expected rolling summary injected into intent system prompt, got: %s", messages[0].Content)
	}
	historyMsgs := messages[1 : len(messages)-1]
	if len(historyMsgs) > maxIntentHistoryMessages {
		t.Fatalf("expected intent history capped at %d messages, got %d", maxIntentHistoryMessages, len(historyMsgs))
	}
	for _, m := range historyMsgs {
		if tokens := estimateChatTokens(m.Content); tokens > maxIntentHistoryMessageTokens {
			t.Fatalf("expected intent history message trimmed <= %d tokens, got %d", maxIntentHistoryMessageTokens, tokens)
		}
	}
}

func TestRollingSummaryTriggersPersistsReusesAndDegradesOnFailure(t *testing.T) {
	ctx := context.Background()
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
	if err := db.Model(&model.KnowledgeBase{}).Where("id = ?", kb.ID).
		Update("retrieval_config", `{"vectorTopN":30,"rerankTopK":3,"scoreThreshold":0.3,"enableRerank":true,"enableKeyword":true}`).Error; err != nil {
		t.Fatal(err)
	}
	session := createChatServiceSession(t, db, user.ID, kb.ID)

	// Seed 6 older messages (3 turns) so with HistoryLimit=2, 4 messages overflow
	// and meet minSummaryDeltaMessages.
	base := time.Now().UTC().Add(-10 * time.Minute)
	seeded := make([]model.ChatMessage, 0, 6)
	for i := 0; i < 6; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msg := model.ChatMessage{
			ID:        uuid.New(),
			SessionID: session.ID,
			Role:      role,
			Content:   fmt.Sprintf("历史消息-%d：关于生产集群部署约束", i),
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if err := db.Create(&msg).Error; err != nil {
			t.Fatal(err)
		}
		seeded = append(seeded, msg)
	}

	var summaryCalls atomic.Int32
	var failSummary atomic.Bool
	provider := &scriptedChatProvider{
		responder: func(_ int, messages []chatcore.Message) (string, error) {
			sys := messages[0].Content
			switch {
			case strings.Contains(sys, "对话上下文压缩器"):
				n := summaryCalls.Add(1)
				if failSummary.Load() {
					return "", errors.New("summary provider unavailable")
				}
				return fmt.Sprintf("- 压缩摘要第%d版：用户关注生产集群部署约束。", n), nil
			case strings.Contains(sys, "意图分类器"):
				return `{"intent":"knowledge_base","standaloneQuery":"生产集群部署规范","reason":"查询资料"}`, nil
			default:
				return "生产集群部署规范如下 [source: 1]。", nil
			}
		},
	}

	svc := NewChatService(
		config.Config{
			VectorTopN:                   30,
			RerankTopK:                   5,
			ChatHistoryLimit:             2,
			ChatHistoryTokenBudget:       2400,
			ChatIntentHistoryTokenBudget: 800,
			ChatContextTokenBudget:       6000,
			ChatSummaryEnabled:           true,
		},
		repository.NewChatRepository(db),
		repository.NewKnowledgeBaseRepository(db),
		&fakeChatRetrieval{response: oneKnowledgeChunk()},
		provider,
	)

	// Turn 1: answer completes without blocking on summary; async summary runs
	// after commit and anchors at seeded[5] (6 overflow messages out of 8 total).
	if _, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "那具体规范是什么？",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("first send failed: %v", err)
	}
	svc.WaitBackgroundSummaries()
	if got := summaryCalls.Load(); got != 1 {
		t.Fatalf("expected 1 async summary call after turn 1, got %d", got)
	}
	var reloaded model.ChatSession
	if err := db.First(&reloaded, "id = ?", session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reloaded.ContextSummary, "压缩摘要第1版") {
		t.Fatalf("expected persisted summary, got %q", reloaded.ContextSummary)
	}
	if reloaded.ContextSummaryUntilMessageID == nil || *reloaded.ContextSummaryUntilMessageID != seeded[5].ID {
		t.Fatalf("expected summary anchor %s, got %#v", seeded[5].ID, reloaded.ContextSummaryUntilMessageID)
	}

	// Turn 2: immediately uses the persisted summary in both intent & answer,
	// and only 2 new overflow messages (< 4) accumulate after commit -> no new summary call.
	callsBeforeTurn2 := len(provider.calls)
	if _, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "还有其他要求吗？",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("second send failed: %v", err)
	}
	svc.WaitBackgroundSummaries()
	if got := summaryCalls.Load(); got != 1 {
		t.Fatalf("expected persisted summary reused without extra call, got %d summary calls", got)
	}
	if !strings.Contains(provider.calls[callsBeforeTurn2][0].Content, "压缩摘要第1版") ||
		!strings.Contains(provider.calls[callsBeforeTurn2+1][0].Content, "压缩摘要第1版") {
		t.Fatalf("expected persisted summary injected into turn 2 intent and answer prompts")
	}

	// Turn 3: after commit, 4 uncovered overflow messages exist; simulate summary
	// failure and verify turn 3 succeeds and keeps the previous valid summary.
	failSummary.Store(true)
	if _, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "最后确认一下回滚方案？",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("third send should degrade gracefully when async summary fails, got: %v", err)
	}
	svc.WaitBackgroundSummaries()
	if got := summaryCalls.Load(); got != 2 {
		t.Fatalf("expected async summary attempt on 4-message delta, got %d", got)
	}
	if err := db.First(&reloaded, "id = ?", session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reloaded.ContextSummary, "压缩摘要第1版") {
		t.Fatalf("expected previous summary preserved on async summary failure, got: %q", reloaded.ContextSummary)
	}
}

func TestEditMessageInvalidatesOrPreservesRollingSummaryByAnchor(t *testing.T) {
	ctx := context.Background()
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
	if err := db.Model(&model.KnowledgeBase{}).Where("id = ?", kb.ID).
		Update("retrieval_config", `{"vectorTopN":30,"rerankTopK":3,"scoreThreshold":0.3,"enableRerank":true,"enableKeyword":true}`).Error; err != nil {
		t.Fatal(err)
	}
	session := createChatServiceSession(t, db, user.ID, kb.ID)

	base := time.Now().UTC().Add(-10 * time.Minute)
	var msgs []model.ChatMessage
	for i := 0; i < 6; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msg := model.ChatMessage{
			ID:        uuid.New(),
			SessionID: session.ID,
			Role:      role,
			Content:   fmt.Sprintf("消息-%d", i),
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if err := db.Create(&msg).Error; err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, msg)
	}

	// Anchor summary at msgs[1] (end of turn 1).
	now := time.Now()
	if _, err := repository.NewChatRepository(db).TryUpdateSessionContextSummary(ctx, user.ID, session.ID, 0, "第一轮摘要", msgs[1].ID, now); err != nil {
		t.Fatal(err)
	}

	provider := &scriptedChatProvider{
		responder: func(_ int, messages []chatcore.Message) (string, error) {
			if strings.Contains(messages[0].Content, "意图分类器") {
				return `{"intent":"knowledge_base","standaloneQuery":"编辑后问题","reason":"查询资料"}`, nil
			}
			return "编辑后回答 [source: 1]。", nil
		},
	}
	svc := NewChatService(
		config.Config{
			VectorTopN:       30,
			RerankTopK:       5,
			ChatHistoryLimit: 2,
			// Keep summary disabled for this test so we inspect pure invalidation/preservation.
			ChatSummaryEnabled: false,
		},
		repository.NewChatRepository(db),
		repository.NewKnowledgeBaseRepository(db),
		&fakeChatRetrieval{response: oneKnowledgeChunk()},
		provider,
	)

	// Case 1: Edit msgs[4] (strictly after anchor msgs[1]) -> summary stays valid and is preserved.
	if _, err := svc.EditMessageAndRegenerate(ctx, user.ID, session.ID, msgs[4].ID, dto.EditChatMessageRequest{
		Content:         "修改第三轮问题",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("edit after anchor failed: %v", err)
	}
	var afterLaterEdit model.ChatSession
	if err := db.First(&afterLaterEdit, "id = ?", session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if afterLaterEdit.ContextSummary != "第一轮摘要" || afterLaterEdit.ContextSummaryUntilMessageID == nil || *afterLaterEdit.ContextSummaryUntilMessageID != msgs[1].ID {
		t.Fatalf("expected summary preserved when editing after anchor, got %q / %#v", afterLaterEdit.ContextSummary, afterLaterEdit.ContextSummaryUntilMessageID)
	}

	// Case 2: Edit msgs[0] (before anchor msgs[1], so msgs[1] is in deleted tail) -> summary ignored & cleared in DB.
	callsBefore := len(provider.calls)
	if _, err := svc.EditMessageAndRegenerate(ctx, user.ID, session.ID, msgs[0].ID, dto.EditChatMessageRequest{
		Content:         "重写第一轮问题",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("edit before anchor failed: %v", err)
	}
	for _, call := range provider.calls[callsBefore:] {
		if strings.Contains(call[0].Content, "第一轮摘要") {
			t.Fatalf("stale summary leaked into prompt when editing before anchor: %s", call[0].Content)
		}
	}
	var afterEarlierEdit model.ChatSession
	if err := db.First(&afterEarlierEdit, "id = ?", session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if afterEarlierEdit.ContextSummary != "" || afterEarlierEdit.ContextSummaryUntilMessageID != nil {
		t.Fatalf("expected summary cleared in DB when editing before anchor, got %q / %#v", afterEarlierEdit.ContextSummary, afterEarlierEdit.ContextSummaryUntilMessageID)
	}
}

func TestFailedEditDoesNotOverwritePersistedSummary(t *testing.T) {
	ctx := context.Background()
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
	if err := db.Model(&model.KnowledgeBase{}).Where("id = ?", kb.ID).
		Update("retrieval_config", `{"vectorTopN":30,"rerankTopK":3,"scoreThreshold":0.3,"enableRerank":true,"enableKeyword":true}`).Error; err != nil {
		t.Fatal(err)
	}
	session := createChatServiceSession(t, db, user.ID, kb.ID)

	base := time.Now().UTC().Add(-20 * time.Minute)
	var msgs []model.ChatMessage
	for i := 0; i < 8; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msg := model.ChatMessage{
			ID:        uuid.New(),
			SessionID: session.ID,
			Role:      role,
			Content:   fmt.Sprintf("消息-%d：原始会话内容", i),
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if err := db.Create(&msg).Error; err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, msg)
	}

	// Anchor old summary at msgs[7], then edit msgs[6] so messages[:6] has 4
	// overflow messages (with HistoryLimit=2) and triggers a new summary call,
	// while the subsequent intent call fails.
	now := time.Now().UTC()
	if _, err := repository.NewChatRepository(db).TryUpdateSessionContextSummary(ctx, user.ID, session.ID, 0, "原会话已提交摘要", msgs[7].ID, now); err != nil {
		t.Fatal(err)
	}

	provider := &scriptedChatProvider{
		responder: func(_ int, messages []chatcore.Message) (string, error) {
			if strings.Contains(messages[0].Content, "对话上下文压缩器") {
				return "未提交编辑生成的临时摘要", nil
			}
			return "", errors.New("intent provider down")
		},
	}
	svc := NewChatService(
		config.Config{
			VectorTopN:         30,
			RerankTopK:         5,
			ChatHistoryLimit:   2,
			ChatSummaryEnabled: true,
		},
		repository.NewChatRepository(db),
		repository.NewKnowledgeBaseRepository(db),
		&fakeChatRetrieval{response: oneKnowledgeChunk()},
		provider,
	)

	if _, err := svc.EditMessageAndRegenerate(ctx, user.ID, session.ID, msgs[6].ID, dto.EditChatMessageRequest{
		Content:         "尝试编辑但生成失败",
		ClientRequestID: uuid.NewString(),
	}); err == nil {
		t.Fatalf("expected edit to fail when intent provider is down")
	}

	var reloaded model.ChatSession
	if err := db.First(&reloaded, "id = ?", session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.ContextSummary != "原会话已提交摘要" || reloaded.ContextSummaryUntilMessageID == nil || *reloaded.ContextSummaryUntilMessageID != msgs[7].ID {
		t.Fatalf("failed edit must not overwrite persisted summary, got %q / %#v", reloaded.ContextSummary, reloaded.ContextSummaryUntilMessageID)
	}
}

type queryMappedRetrieval struct {
	queries []string
	byQuery map[string][]dto.SearchResultResponse
}

func (r *queryMappedRetrieval) Search(_ context.Context, _ uuid.UUID, _ uuid.UUID, req dto.SearchRequest) (*dto.SearchResponse, error) {
	r.queries = append(r.queries, req.Query)
	return &dto.SearchResponse{Items: r.byQuery[req.Query]}, nil
}

func TestSubQueryDecompositionMergesDeduplicatesAndRespectsDiversityCap(t *testing.T) {
	ctx := context.Background()
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
	if err := db.Model(&model.KnowledgeBase{}).Where("id = ?", kb.ID).
		Update("retrieval_config", `{"vectorTopN":30,"rerankTopK":3,"scoreThreshold":0.3,"enableRerank":true,"enableKeyword":true}`).Error; err != nil {
		t.Fatal(err)
	}
	session := createChatServiceSession(t, db, user.ID, kb.ID)

	docA := uuid.NewString()
	docB := uuid.NewString()
	sharedChunk := uuid.NewString()
	score := func(v float64) *float64 { return &v }

	retrieval := &queryMappedRetrieval{
		byQuery: map[string][]dto.SearchResultResponse{
			"Pod 驱逐策略": {
				{ChunkID: sharedChunk, DocumentID: docA, Filename: "eviction.md", Content: "驱逐条件1", RerankScore: score(0.95)},
				{ChunkID: uuid.NewString(), DocumentID: docA, Filename: "eviction.md", Content: "驱逐条件2", RerankScore: score(0.90)},
				{ChunkID: uuid.NewString(), DocumentID: docA, Filename: "eviction.md", Content: "驱逐条件3", RerankScore: score(0.88)},
			},
			"PriorityClass 抢占规则": {
				{ChunkID: sharedChunk, DocumentID: docA, Filename: "eviction.md", Content: "驱逐条件1", RerankScore: score(0.70)},
				{ChunkID: uuid.NewString(), DocumentID: docB, Filename: "priority.md", Content: "抢占规则", RerankScore: score(0.85)},
			},
		},
	}

	provider := &scriptedChatProvider{
		responder: func(_ int, messages []chatcore.Message) (string, error) {
			if strings.Contains(messages[0].Content, "意图分类器") {
				return `{"intent":"knowledge_base","standaloneQuery":"Pod 驱逐与抢占规则","standaloneQueries":["Pod 驱逐策略","PriorityClass 抢占规则","Pod 驱逐策略"],"reason":"跨文档多条件问题"}`, nil
			}
			return "综合驱逐与抢占规则 [source: 1][source: 2]。", nil
		},
	}

	svc := NewChatService(
		config.Config{
			VectorTopN:               30,
			RerankTopK:               3,
			RetrievalMaxChunksPerDoc: 2,
			ChatHistoryLimit:         10,
		},
		repository.NewChatRepository(db),
		repository.NewKnowledgeBaseRepository(db),
		retrieval,
		provider,
	)

	res, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "Pod 驱逐和 PriorityClass 抢占怎么配合？",
		ClientRequestID: uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if len(retrieval.queries) != 2 {
		t.Fatalf("expected 2 deduplicated sub-queries, got %#v", retrieval.queries)
	}
	if len(res.Citations) != 3 {
		t.Fatalf("expected 3 merged citations, got %d", len(res.Citations))
	}
	docCounts := map[string]int{}
	for _, c := range res.Citations {
		docCounts[c.DocumentID]++
	}
	if docCounts[docA] != 2 || docCounts[docB] != 1 {
		t.Fatalf("expected per-doc diversity cap across sub-queries (docA=2, docB=1), got %#v", docCounts)
	}
}

func TestChatAuxModelUsedForIntentAndAsyncSummaryOnly(t *testing.T) {
	ctx := context.Background()
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
	if err := db.Model(&model.KnowledgeBase{}).Where("id = ?", kb.ID).
		Update("retrieval_config", `{"vectorTopN":30,"rerankTopK":3,"scoreThreshold":0.3,"enableRerank":true,"enableKeyword":true}`).Error; err != nil {
		t.Fatal(err)
	}
	session := createChatServiceSession(t, db, user.ID, kb.ID)

	base := time.Now().UTC().Add(-10 * time.Minute)
	for i := 0; i < 6; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		if err := db.Create(&model.ChatMessage{
			ID:        uuid.New(),
			SessionID: session.ID,
			Role:      role,
			Content:   fmt.Sprintf("历史-%d", i),
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	provider := &scriptedChatProvider{
		responder: func(_ int, messages []chatcore.Message) (string, error) {
			sys := messages[0].Content
			switch {
			case strings.Contains(sys, "对话上下文压缩器"):
				return "摘要要点", nil
			case strings.Contains(sys, "意图分类器"):
				return `{"intent":"knowledge_base","standaloneQuery":"部署规范","reason":"查询"}`, nil
			default:
				return "主模型回答 [source: 1]。", nil
			}
		},
	}

	svc := NewChatService(
		config.Config{
			ChatModel:          "main-model",
			ChatAuxModel:       "fast-aux-model",
			VectorTopN:         30,
			RerankTopK:         5,
			ChatHistoryLimit:   2,
			ChatSummaryEnabled: true,
		},
		repository.NewChatRepository(db),
		repository.NewKnowledgeBaseRepository(db),
		&fakeChatRetrieval{response: oneKnowledgeChunk()},
		provider,
	)

	if _, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "部署规范是什么？",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("send failed: %v", err)
	}
	svc.WaitBackgroundSummaries()

	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.calls) != 3 {
		t.Fatalf("expected 3 calls (intent, answer, async summary), got %d", len(provider.calls))
	}
	for i, call := range provider.calls {
		sys := call[0].Content
		gotModel := provider.models[i]
		if strings.Contains(sys, "意图分类器") || strings.Contains(sys, "对话上下文压缩器") {
			if gotModel != "fast-aux-model" {
				t.Fatalf("expected aux model for call %d, got %q", i, gotModel)
			}
		} else if gotModel != "" {
			t.Fatalf("expected main answer call %d to use default chat model (empty override), got %q", i, gotModel)
		}
	}
}
