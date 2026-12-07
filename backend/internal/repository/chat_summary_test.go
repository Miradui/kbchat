package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"kbchat/backend/internal/model"
)

func summaryFixture(t *testing.T, db *gorm.DB) (model.ChatSession, []model.ChatMessage) {
	t.Helper()
	user := model.User{Username: "summary-" + uuid.NewString(), PasswordHash: "hash"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	kb := model.KnowledgeBase{OwnerID: user.ID, Name: "summary"}
	if err := db.Create(&kb).Error; err != nil {
		t.Fatal(err)
	}
	session := model.ChatSession{UserID: user.ID, KnowledgeBaseID: kb.ID}
	if err := db.Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	var messages []model.ChatMessage
	for i := 0; i < 6; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		m := model.ChatMessage{SessionID: session.ID, Role: role, Content: "original", CreatedAt: time.Now().UTC().Add(time.Duration(i-6) * time.Minute)}
		if err := db.Create(&m).Error; err != nil {
			t.Fatal(err)
		}
		messages = append(messages, m)
	}
	return session, messages
}

func TestSummaryRevisionAndAnchorGuards(t *testing.T) {
	db := newChatRepositoryTestDB(t)
	session, m := summaryFixture(t, db)
	repo := NewChatRepository(db)
	ctx := context.Background()
	write := func(rev int64, anchor uuid.UUID, text string, want bool) {
		t.Helper()
		ok, err := repo.TryUpdateSessionContextSummary(ctx, session.UserID, session.ID, rev, text, anchor, time.Now())
		if err != nil || ok != want {
			t.Fatalf("write %q applied=%v err=%v want=%v", text, ok, err, want)
		}
	}
	write(0, m[1].ID, "first", true)
	write(0, m[1].ID, "same", false)
	write(0, m[0].ID, "older", false)
	write(1, m[3].ID, "future revision", false)
	other, otherMessages := summaryFixture(t, db)
	_ = other
	write(0, otherMessages[3].ID, "cross session", false)
	write(0, m[3].ID, "newer", true)
	snapshot, err := repo.LoadSummarySnapshot(ctx, session.UserID, session.ID)
	if err != nil || snapshot == nil || snapshot.Session.HistoryRevision != 0 || len(snapshot.Messages) != 6 {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	if s, err := repo.LoadSummarySnapshot(ctx, uuid.New(), session.ID); err != nil || s != nil {
		t.Fatal("wrong owner snapshot accepted")
	}
	if err := repo.ArchiveSession(ctx, session.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	write(0, m[5].ID, "archived", false)
	if err := repo.UnarchiveSession(ctx, session.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	write(0, m[5].ID, "deleted", false)
}

func TestSummaryEditRevisionAndPreservation(t *testing.T) {
	for _, target := range []int{0, 2, 4} {
		t.Run(string(rune('0'+target)), func(t *testing.T) {
			db := newChatRepositoryTestDB(t)
			session, m := summaryFixture(t, db)
			repo := NewChatRepository(db)
			ctx := context.Background()
			stamp := time.Now().UTC()
			if ok, err := repo.TryUpdateSessionContextSummary(ctx, session.UserID, session.ID, 0, "kept", m[2].ID, stamp); err != nil || !ok {
				t.Fatal(err)
			}
			edited := m[target]
			edited.Content = "edited"
			request := uuid.New()
			edited.ClientRequestID = &request
			answer := model.ChatMessage{SessionID: session.ID, Role: "assistant", Content: "new", CreatedAt: time.Now().UTC()}
			// A rejected tail and a late insert failure must leave revision and summary intact.
			if err := repo.ReplaceMessageTail(ctx, session.ID, m[target].ID, nil, nil, &edited, &answer); !errors.Is(err, ErrChatMessageChanged) {
				t.Fatalf("stale edit: %v", err)
			}
			failedAnswer := answer
			failedAnswer.ID = m[0].ID
			if err := repo.ReplaceMessageTail(ctx, session.ID, m[target].ID, nil, messageIDs(m[target+1:]), &edited, &failedAnswer); err == nil {
				t.Fatal("expected duplicate insert failure")
			}
			before, err := repo.LoadSummarySnapshot(ctx, session.UserID, session.ID)
			if err != nil || before.Session.HistoryRevision != 0 || before.Session.ContextSummary != "kept" || len(before.Messages) != 6 {
				t.Fatalf("failed edit changed state: %+v %v", before, err)
			}
			if err := repo.ReplaceMessageTail(ctx, session.ID, m[target].ID, nil, messageIDs(m[target+1:]), &edited, &answer); err != nil {
				t.Fatal(err)
			}
			after, err := repo.LoadSummarySnapshot(ctx, session.UserID, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Session.HistoryRevision != 1 {
				t.Fatalf("revision=%d", after.Session.HistoryRevision)
			}
			if target > 2 {
				if after.Session.ContextSummary != "kept" || after.Session.ContextSummaryUntilMessageID == nil || *after.Session.ContextSummaryUntilMessageID != m[2].ID || !after.Session.ContextSummaryUpdatedAt.Equal(stamp) {
					t.Fatal("prior summary lost")
				}
			} else if after.Session.ContextSummary != "" || after.Session.ContextSummaryUntilMessageID != nil || after.Session.ContextSummaryUpdatedAt != nil {
				t.Fatal("edited summary not fully cleared")
			}
			if ok, err := repo.TryUpdateSessionContextSummary(ctx, session.UserID, session.ID, 0, "stale", m[0].ID, time.Now()); err != nil || ok {
				t.Fatalf("stale summary accepted: %v %v", ok, err)
			}
			if err := repo.CreateMessage(ctx, &model.ChatMessage{SessionID: session.ID, Role: "assistant", Content: "append"}); err != nil {
				t.Fatal(err)
			}
			final, err := repo.LoadSummarySnapshot(ctx, session.UserID, session.ID)
			if err != nil || final.Session.HistoryRevision != 1 {
				t.Fatal("append incremented revision")
			}
		})
	}
}

func TestSummaryMissingAnchorAndEquivalentTimestamp(t *testing.T) {
	db := newChatRepositoryTestDB(t)
	session, m := summaryFixture(t, db)
	repo := NewChatRepository(db)
	ctx := context.Background()
	for _, anchor := range []*uuid.UUID{nil, func() *uuid.UUID { id := uuid.New(); return &id }()} {
		if err := db.Model(&session).Updates(map[string]any{"context_summary": "orphan", "context_summary_until_message_id": anchor}).Error; err != nil {
			t.Fatal(err)
		}
		if ok, err := repo.TryUpdateSessionContextSummary(ctx, session.UserID, session.ID, 0, "repaired", m[0].ID, time.Now()); err != nil || !ok {
			t.Fatalf("orphan repair=%v %v", ok, err)
		}
	}
	// SQLite stores timestamps as strings; equal instants with different offsets
	// must use UUID order instead of lexicographic timestamp representation.
	low := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	high := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	instant := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	a := model.ChatMessage{ID: low, SessionID: session.ID, Role: "user", Content: "a", CreatedAt: instant.In(time.FixedZone("east", 8*3600))}
	b := model.ChatMessage{ID: high, SessionID: session.ID, Role: "assistant", Content: "b", CreatedAt: instant}
	if err := db.Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&session).Update("context_summary_until_message_id", a.ID).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.TryUpdateSessionContextSummary(ctx, session.UserID, session.ID, 0, "equal instant forward", b.ID, time.Now()); err != nil || !ok {
		t.Fatalf("equal instant forward=%v %v", ok, err)
	}
	if ok, err := repo.TryUpdateSessionContextSummary(ctx, session.UserID, session.ID, 0, "equal instant backward", a.ID, time.Now()); err != nil || ok {
		t.Fatalf("equal instant backward=%v %v", ok, err)
	}
}
