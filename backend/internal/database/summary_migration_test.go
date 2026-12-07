package database

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"kbchat/backend/internal/model"
)

func TestPostgresSummaryRevisionMigrationInvalidatesOnce(t *testing.T) {
	db := newMigrationTestDB(t)
	applyTestMigrations(t, db, "052_chat_session_context_summary.sql")
	user := model.User{Username: "summary-migration", PasswordHash: "hash"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	kb := model.KnowledgeBase{OwnerID: user.ID, Name: "summary migration"}
	if err := db.Create(&kb).Error; err != nil {
		t.Fatal(err)
	}
	sessionID, anchorID := uuid.New(), uuid.New()
	// The model now has revision; use SQL to seed the actual pre-migration table.
	if err := db.Exec(`INSERT INTO chat_sessions (id,user_id,knowledge_base_id,context_summary,context_summary_updated_at) VALUES (?,?,?,'legacy',?)`, sessionID, user.ID, kb.ID, time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO chat_messages (id,session_id,role,content) VALUES (?,?,'user','question')`, anchorID, sessionID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE chat_sessions SET context_summary_until_message_id = ? WHERE id = ?`, anchorID, sessionID).Error; err != nil {
		t.Fatal(err)
	}
	executeTestMigration(t, db, "053_chat_session_history_revision.sql")
	var session model.ChatSession
	if err := db.First(&session, "id = ?", sessionID).Error; err != nil {
		t.Fatal(err)
	}
	if session.HistoryRevision != 0 || session.ContextSummary != "" || session.ContextSummaryUntilMessageID != nil || session.ContextSummaryUpdatedAt != nil {
		t.Fatalf("legacy summary survived: %+v", session)
	}
	stamp := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.Model(&session).Updates(map[string]any{"history_revision": 3, "context_summary": "fresh", "context_summary_until_message_id": anchorID, "context_summary_updated_at": stamp}).Error; err != nil {
		t.Fatal(err)
	}
	executeTestMigration(t, db, "053_chat_session_history_revision.sql")
	if err := db.First(&session, "id = ?", sessionID).Error; err != nil {
		t.Fatal(err)
	}
	if session.HistoryRevision != 3 || session.ContextSummary != "fresh" || session.ContextSummaryUntilMessageID == nil || *session.ContextSummaryUntilMessageID != anchorID || session.ContextSummaryUpdatedAt == nil || !session.ContextSummaryUpdatedAt.Equal(stamp) {
		t.Fatalf("rerun damaged fresh summary: %+v", session)
	}
}
