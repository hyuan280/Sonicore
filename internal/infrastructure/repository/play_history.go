package repository

import (
	"context"
	"database/sql"

	"github.com/sonicore/server/internal/core/domain"
)

// RecordPlayHistory updates playback time while keeping the ID used by history selections.
func RecordPlayHistory(ctx context.Context, db *sql.DB, userID, trackID, libraryID string) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO play_history (id, user_id, track_id, library_id, played_at)
		 VALUES ($1, $2, $3, $4, NOW())
		 ON CONFLICT (user_id, track_id) DO UPDATE
		 SET library_id = EXCLUDED.library_id, played_at = GREATEST(play_history.played_at, EXCLUDED.played_at)`,
		domain.NewID(), userID, trackID, libraryID)
	return err
}
