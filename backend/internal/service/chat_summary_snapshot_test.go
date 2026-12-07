package service

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	chatcore "kbchat/backend/internal/chat"
	"kbchat/backend/internal/config"
	"kbchat/backend/internal/model"
	"kbchat/backend/internal/repository"
)

func TestRollingSummaryCheapPrecheckAndAuthoritativeSnapshot(t *testing.T) {
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
	session := createChatServiceSession(t, db, user.ID, kb.ID)
	var queries atomic.Int32
	if err := db.Callback().Query().Before("gorm:query").Register("summary-count", func(*gorm.DB) { queries.Add(1) }); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var prompt string
	provider := &scriptedChatProvider{responder: func(_ int, m []chatcore.Message) (string, error) {
		calls.Add(1)
		prompt = m[1].Content
		return "authoritative summary", nil
	}}
	repo := repository.NewChatRepository(db)
	svc := NewChatService(config.Config{ChatSummaryEnabled: true, ChatHistoryLimit: 2}, repo, repository.NewKnowledgeBaseRepository(db), nil, provider)
	history := make([]model.ChatMessage, 6)
	for i := range history {
		history[i] = model.ChatMessage{ID: uuid.New(), SessionID: session.ID, Role: "user", Content: "caller-stale", CreatedAt: time.Now().UTC().Add(time.Duration(i-10) * time.Minute)}
	}
	for _, n := range []int{0, 2, 5} {
		svc.scheduleRollingSummary(user.ID, &session, history[:n])
		svc.WaitBackgroundSummaries()
	}
	if calls.Load() != 0 || queries.Load() != 0 {
		t.Fatalf("cheap precheck queried=%d calls=%d", queries.Load(), calls.Load())
	}
	for _, m := range history {
		m.Content = "database-current"
		if err := db.Create(&m).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&session).Update("history_revision", 7).Error; err != nil {
		t.Fatal(err)
	}
	svc.scheduleRollingSummary(user.ID, &session, history)
	svc.WaitBackgroundSummaries()
	if calls.Load() != 1 || strings.Contains(prompt, "caller-stale") || !strings.Contains(prompt, "database-current") {
		t.Fatalf("not authoritative: calls=%d prompt=%s", calls.Load(), prompt)
	}
	snapshot, err := repo.LoadSummarySnapshot(context.Background(), user.ID, session.ID)
	if err != nil || snapshot.Session.ContextSummary != "authoritative summary" {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	// Caller still believes there is overflow delta, but authoritative progress
	// has already covered it: the second scheduling attempt must not call a model.
	svc.scheduleRollingSummary(user.ID, &session, history)
	svc.WaitBackgroundSummaries()
	if calls.Load() != 1 {
		t.Fatal("snapshot threshold was not rechecked")
	}
}

func TestRollingSummaryDiscardsEditedSameIDAnchorAcrossServices(t *testing.T) {
	db := newChatServiceTestDB(t)
	user := createChatServiceUser(t, db)
	kb := createChatServiceKnowledgeBase(t, db, user.ID)
	session := createChatServiceSession(t, db, user.ID, kb.ID)
	repo := repository.NewChatRepository(db)
	var history []model.ChatMessage
	for i := 0; i < 6; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		m := model.ChatMessage{SessionID: session.ID, Role: role, Content: strings.Repeat("原始记录", 40), CreatedAt: time.Now().UTC().Add(time.Duration(i-10) * time.Minute)}
		if err := db.Create(&m).Error; err != nil {
			t.Fatal(err)
		}
		history = append(history, m)
	}
	started, release := make(chan struct{}), make(chan struct{})
	provider := &scriptedChatProvider{responder: func(_ int, _ []chatcore.Message) (string, error) {
		close(started)
		<-release
		return "stale pre-edit summary", nil
	}}
	svc := NewChatService(config.Config{ChatSummaryEnabled: true, ChatHistoryLimit: 3}, repo, repository.NewKnowledgeBaseRepository(db), nil, provider)
	// Three long overflow messages meet the 400-token alternative threshold.
	svc.scheduleRollingSummary(user.ID, &session, history)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("summary did not start")
	}
	// A separate repository instance edits the exact anchor without deleting its ID.
	edited := history[2]
	edited.Content = "edited at anchor"
	request := uuid.New()
	edited.ClientRequestID = &request
	answer := model.ChatMessage{SessionID: session.ID, Role: "assistant", Content: "new answer", CreatedAt: time.Now().UTC()}
	err := repository.NewChatRepository(db).ReplaceMessageTail(context.Background(), session.ID, history[2].ID, nil, []uuid.UUID{history[3].ID, history[4].ID, history[5].ID}, &edited, &answer)
	close(release)
	svc.WaitBackgroundSummaries()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := repo.LoadSummarySnapshot(context.Background(), user.ID, session.ID)
	if err != nil || snapshot == nil || snapshot.Session.HistoryRevision != 1 || snapshot.Session.ContextSummary != "" || snapshot.Messages[2].ID != history[2].ID {
		t.Fatalf("stale summary survived same-ID edit: %+v %v", snapshot, err)
	}
}
