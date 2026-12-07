package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"kbchat/backend/internal/model"
)

// Two independent pools exercise actual PostgreSQL blocking, not SQLite's
// locking-clause omission or a process-local summary mutex.
func TestPostgresSummaryLockFencesRevisionAndProgress(t *testing.T) {
	db1, db2 := newPostgresConcurrencyTestDBs(t)
	for _, sql := range []string{
		`ALTER TABLE chat_sessions ADD COLUMN archived_at TIMESTAMPTZ, ADD COLUMN context_summary TEXT NOT NULL DEFAULT '', ADD COLUMN context_summary_until_message_id UUID, ADD COLUMN context_summary_updated_at TIMESTAMPTZ, ADD COLUMN history_revision BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE chat_messages ADD COLUMN created_at TIMESTAMPTZ`,
	} {
		if err := db1.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	owner, session, early, late := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if err := db1.Exec(`INSERT INTO chat_sessions(id,user_id) VALUES (?,?)`, session, owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db1.Exec(`INSERT INTO chat_messages(id,session_id,role,content,created_at) VALUES (?,?,'user','before',now()-interval '2 minutes'), (?,?,'assistant','later',now()-interval '1 minute')`, early, session, late, session).Error; err != nil {
		t.Fatal(err)
	}
	var backendPID int
	if err := db2.Raw(`SELECT pg_backend_pid()`).Scan(&backendPID).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewChatRepository(db2)
	for _, scenario := range []string{"revision", "progress", "snapshot"} {
		t.Run(scenario, func(t *testing.T) {
			tx := db1.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			if err := tx.Exec(`SELECT id FROM chat_sessions WHERE id = ? FOR UPDATE`, session).Error; err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "revision":
				if err := tx.Exec(`UPDATE chat_sessions SET history_revision = 1 WHERE id = ?`, session).Error; err != nil {
					t.Fatal(err)
				}
			case "progress":
				if err := tx.Exec(`UPDATE chat_sessions SET context_summary = 'newer', context_summary_until_message_id = ? WHERE id = ?`, late, session).Error; err != nil {
					t.Fatal(err)
				}
			case "snapshot":
				if err := tx.Exec(`UPDATE chat_sessions SET history_revision = 2 WHERE id = ?`, session).Error; err != nil {
					t.Fatal(err)
				}
				if err := tx.Exec(`UPDATE chat_messages SET content = 'edited' WHERE id = ?`, early).Error; err != nil {
					t.Fatal(err)
				}
			}
			type result struct {
				applied  bool
				err      error
				snapshot *ChatSummarySnapshot
			}
			done := make(chan result, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			go func() {
				if scenario == "snapshot" {
					s, e := repo.LoadSummarySnapshot(ctx, owner, session)
					done <- result{snapshot: s, err: e}
					return
				}
				rev := int64(0)
				if scenario == "progress" {
					rev = 1
				}
				ok, e := repo.TryUpdateSessionContextSummary(ctx, owner, session, rev, "stale", early, time.Now())
				done <- result{applied: ok, err: e}
			}()
			waitForSummaryLock(t, tx, backendPID)
			if err := tx.Commit().Error; err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				if got.err != nil || got.applied {
					t.Fatalf("stale write accepted or errored: %+v", got)
				}
				if scenario == "snapshot" && (got.snapshot == nil || got.snapshot.Session.HistoryRevision != 2 || got.snapshot.Messages[0].Content != "edited") {
					t.Fatalf("mixed snapshot: %+v", got.snapshot)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestPostgresSummaryAndSameIDEditBothCommitOrders(t *testing.T) {
	for _, summaryFirst := range []bool{false, true} {
		name := "edit-first"
		if summaryFirst {
			name = "summary-first"
		}
		t.Run(name, func(t *testing.T) {
			db1, db2 := newPostgresConcurrencyTestDBs(t)
			for _, sql := range []string{
				`ALTER TABLE chat_sessions ADD COLUMN archived_at TIMESTAMPTZ, ADD COLUMN context_summary TEXT NOT NULL DEFAULT '', ADD COLUMN context_summary_until_message_id UUID REFERENCES chat_messages(id) ON DELETE SET NULL, ADD COLUMN context_summary_updated_at TIMESTAMPTZ, ADD COLUMN history_revision BIGINT NOT NULL DEFAULT 0`,
				`ALTER TABLE chat_messages ADD COLUMN created_at TIMESTAMPTZ, ADD COLUMN client_request_id UUID, ADD COLUMN citations JSONB, ADD COLUMN rerank_fallback JSONB, ADD COLUMN feedback_rating TEXT, ADD COLUMN feedback_updated_at TIMESTAMPTZ, ADD COLUMN feedback_reason TEXT, ADD COLUMN feedback_comment TEXT, ADD COLUMN intent TEXT, ADD COLUMN retrieval_query TEXT, ADD COLUMN retrieval_query_norm TEXT, ADD COLUMN answer_status TEXT`,
			} {
				if err := db1.Exec(sql).Error; err != nil {
					t.Fatal(err)
				}
			}
			owner, session, anchor, tail := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			if err := db1.Exec(`INSERT INTO chat_sessions(id,user_id) VALUES (?,?)`, session, owner).Error; err != nil {
				t.Fatal(err)
			}
			if err := db1.Exec(`INSERT INTO chat_messages(id,session_id,role,content,created_at) VALUES (?,?,'user','before',now()-interval '2 minutes'), (?,?,'assistant','tail',now()-interval '1 minute')`, anchor, session, tail, session).Error; err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			snapshot, err := NewChatRepository(db1).LoadSummarySnapshot(ctx, owner, session)
			if err != nil {
				t.Fatal(err)
			}
			writeSummary := func() bool {
				t.Helper()
				ok, err := NewChatRepository(db1).TryUpdateSessionContextSummary(ctx, owner, session, snapshot.Session.HistoryRevision, "stale before edit", anchor, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				return ok
			}
			if summaryFirst && !writeSummary() {
				t.Fatal("valid summary before edit was rejected")
			}
			edited := snapshot.Messages[0]
			edited.Content = "after edit"
			request := uuid.New()
			edited.ClientRequestID = &request
			answer := model.ChatMessage{SessionID: session, Role: "assistant", Content: "new answer", CreatedAt: time.Now().UTC()}
			if err := NewChatRepository(db2).ReplaceMessageTail(ctx, session, anchor, nil, []uuid.UUID{tail}, &edited, &answer); err != nil {
				t.Fatal(err)
			}
			if !summaryFirst && writeSummary() {
				t.Fatal("old revision restored summary at retained user ID")
			}
			final, err := NewChatRepository(db2).LoadSummarySnapshot(ctx, owner, session)
			if err != nil || final == nil {
				t.Fatalf("read final snapshot: %v", err)
			}
			if final.Session.HistoryRevision != 1 || final.Session.ContextSummary != "" || final.Session.ContextSummaryUntilMessageID != nil || final.Session.ContextSummaryUpdatedAt != nil || final.Messages[0].ID != anchor || final.Messages[0].Content != "after edit" {
				t.Fatal("edit and summary order violated revision or invalidation")
			}
		})
	}
}

func waitForSummaryLock(t *testing.T, tx *gorm.DB, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var blocked bool
		if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pid = ? AND wait_event_type = 'Lock')`, pid).Scan(&blocked).Error; err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		// Each observation needs fresh activity data inside the lock holder's tx.
		if err := tx.Exec(`SELECT pg_stat_clear_snapshot()`).Error; err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("second database pool did not block on the session row lock")
}
