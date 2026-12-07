package repository

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"kbchat/backend/internal/model"
)

// ChatSummarySnapshot couples the revision and summary with the transcript
// observed under the same lock used by content writers.
type ChatSummarySnapshot struct {
	Session  model.ChatSession
	Messages []model.ChatMessage
}

func (r *ChatRepository) LoadSummarySnapshot(ctx context.Context, userID, sessionID uuid.UUID) (*ChatSummarySnapshot, error) {
	var snapshot ChatSummarySnapshot
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ? AND archived_at IS NULL", sessionID, userID).First(&snapshot.Session).Error; err != nil {
			return err
		}
		return tx.Where("session_id = ?", sessionID).Order("created_at asc, id asc").Find(&snapshot.Messages).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &snapshot, nil
}

// TryUpdateSessionContextSummary serializes the final validation and write.
// Stale work is an expected no-op, including another worker reaching the same
// or a later anchor while this worker was calling the provider without a lock.
func (r *ChatRepository) TryUpdateSessionContextSummary(ctx context.Context, userID, sessionID uuid.UUID, expectedRevision int64, summary string, anchorID uuid.UUID, updatedAt time.Time) (bool, error) {
	applied := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var session model.ChatSession
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ? AND archived_at IS NULL", sessionID, userID).First(&session).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if session.HistoryRevision != expectedRevision {
			return nil
		}
		var anchor model.ChatMessage
		if err := tx.Where("id = ? AND session_id = ?", anchorID, sessionID).First(&anchor).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if session.ContextSummaryUntilMessageID != nil {
			var previous model.ChatMessage
			err := tx.Where("id = ? AND session_id = ?", *session.ContextSummaryUntilMessageID, sessionID).First(&previous).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err == nil && !summaryAnchorAfter(anchor, previous) {
				return nil
			}
		}
		result := tx.Model(&model.ChatSession{}).Where("id = ?", sessionID).Updates(map[string]any{
			"context_summary":                  summary,
			"context_summary_until_message_id": anchorID,
			"context_summary_updated_at":       updatedAt,
		})
		applied = result.RowsAffected == 1
		return result.Error
	})
	return applied && err == nil, err
}

func summaryAnchorAfter(next, previous model.ChatMessage) bool {
	if next.CreatedAt.Equal(previous.CreatedAt) {
		return bytes.Compare(next.ID[:], previous.ID[:]) > 0
	}
	return next.CreatedAt.After(previous.CreatedAt)
}
