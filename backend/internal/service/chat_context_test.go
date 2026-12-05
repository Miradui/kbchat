package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	calls     [][]chatcore.Message
	responder func(callIndex int, messages []chatcore.Message) (string, error)
}

func (p *scriptedChatProvider) Chat(_ context.Context, messages []chatcore.Message) (string, error) {
	copied := append([]chatcore.Message(nil), messages...)
	p.calls = append(p.calls, copied)
	return p.responder(len(p.calls)-1, copied)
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

	summaryCalls := 0
	failSummary := false
	provider := &scriptedChatProvider{
		responder: func(_ int, messages []chatcore.Message) (string, error) {
			sys := messages[0].Content
			switch {
			case strings.Contains(sys, "对话上下文压缩器"):
				summaryCalls++
				if failSummary {
					return "", errors.New("summary provider unavailable")
				}
				return fmt.Sprintf("- 压缩摘要第%d版：用户关注生产集群部署约束。", summaryCalls), nil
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

	// Turn 1: 4 overflow messages trigger 1 summary call + 1 intent + 1 answer.
	if _, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "那具体规范是什么？",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("first send failed: %v", err)
	}
	if summaryCalls != 1 {
		t.Fatalf("expected 1 summary call on overflow, got %d", summaryCalls)
	}
	var reloaded model.ChatSession
	if err := db.First(&reloaded, "id = ?", session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reloaded.ContextSummary, "压缩摘要第1版") {
		t.Fatalf("expected persisted summary, got %q", reloaded.ContextSummary)
	}
	if reloaded.ContextSummaryUntilMessageID == nil || *reloaded.ContextSummaryUntilMessageID != seeded[3].ID {
		t.Fatalf("expected summary anchor %s, got %#v", seeded[3].ID, reloaded.ContextSummaryUntilMessageID)
	}
	// Verify both intent (call 1) and answer (call 2) received the fresh summary.
	if !strings.Contains(provider.calls[1][0].Content, "压缩摘要第1版") || !strings.Contains(provider.calls[2][0].Content, "压缩摘要第1版") {
		t.Fatalf("expected fresh summary injected into intent and answer prompts")
	}

	// Turn 2: only 2 new overflow messages (< minSummaryDeltaMessages and < minSummaryDeltaTokens),
	// so persisted summary is reused with zero new summary calls.
	if _, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "还有其他要求吗？",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("second send failed: %v", err)
	}
	if summaryCalls != 1 {
		t.Fatalf("expected persisted summary reused without extra call, got %d summary calls", summaryCalls)
	}

	// Turn 3: now 4 uncovered overflow messages exist; simulate summary provider failure
	// and verify the turn still completes gracefully using the previous summary.
	failSummary = true
	if _, err := svc.SendMessage(ctx, user.ID, session.ID, dto.SendChatMessageRequest{
		Content:         "最后确认一下回滚方案？",
		ClientRequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("third send should degrade gracefully when summary fails, got: %v", err)
	}
	if summaryCalls != 2 {
		t.Fatalf("expected summary attempt on 4-message delta, got %d", summaryCalls)
	}
	// Latest answer call should still carry the previous valid summary.
	latestAnswerSys := provider.calls[len(provider.calls)-1][0].Content
	if !strings.Contains(latestAnswerSys, "压缩摘要第1版") {
		t.Fatalf("expected previous summary preserved on summary failure, got: %s", latestAnswerSys)
	}
}

func TestEditMessageInvalidatesOrPreservesRollingSummaryByAnchor(t *testing.T) {
	ctx := context.Background()
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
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
	if err := repository.NewChatRepository(db).UpdateSessionContextSummary(ctx, session.ID, "第一轮摘要", &msgs[1].ID, now); err != nil {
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
	if err := repository.NewChatRepository(db).UpdateSessionContextSummary(ctx, session.ID, "原会话已提交摘要", &msgs[7].ID, now); err != nil {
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
