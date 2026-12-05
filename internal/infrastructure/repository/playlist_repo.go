package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/lib/pq"

	"github.com/sonicore/server/internal/core/domain"
)

type PlaylistRepo struct {
	db *sql.DB
}

var ErrPlaylistNameExists = errors.New("playlist name already exists")
var ErrPlaylistTrackUnavailable = errors.New("missing or inaccessible playlist track")

// LockPlaylistNames serializes name changes for one owner.
func LockPlaylistNames(ctx context.Context, tx *sql.Tx, ownerID string) error {
	var owner string
	return tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE`, ownerID).Scan(&owner)
}

// CheckPlaylistName requires the owner lock. Existing duplicate names are
// preserved, but new duplicates cannot be created.
func CheckPlaylistName(ctx context.Context, tx *sql.Tx, ownerID, name, excludeID string) error {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM playlists WHERE owner_id = $1 AND name = $2 AND id <> $3
	) AND NOT EXISTS (
		SELECT 1 FROM playlists WHERE owner_id = $1 AND name = $2 AND id = $3
	)`, ownerID, name, excludeID).Scan(&exists)
	if err == nil && exists {
		return ErrPlaylistNameExists
	}
	return err
}

func NewPlaylistRepo(db *sql.DB) *PlaylistRepo {
	return &PlaylistRepo{db: db}
}

// marshalTrackIDs serializes the track list, normalizing nil to an empty JSON
// array. A nil slice marshals to JSON null, which jsonb_array_elements_text
// rejects as a scalar and would break callers that expand the column.
func marshalTrackIDs(ids []string) []byte {
	if ids == nil {
		ids = []string{}
	}
	b, _ := json.Marshal(ids)
	return b
}

// Create publishes the playlist, all of its tracks and their heat together.
func (r *PlaylistRepo) Create(ctx context.Context, p *domain.Playlist) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := LockPlaylistNames(ctx, tx, p.OwnerID); err != nil {
		return err
	}
	if err := CheckPlaylistName(ctx, tx, p.OwnerID, p.Name, ""); err != nil {
		return err
	}
	if err := lockPlaylistTracks(ctx, tx, p.OwnerID, p.TrackIDs, p.TrackIDs); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO playlists (id, name, owner_id, is_public, track_ids, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		p.ID, p.Name, p.OwnerID, p.IsPublic, string(marshalTrackIDs(p.TrackIDs)), p.CreatedAt, p.UpdatedAt); err != nil {
		return err
	}
	if err := NewHeatRepo(r.db).AwardPlaylistBatch(ctx, tx, p.ID, p.OwnerID, p.TrackIDs); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *PlaylistRepo) FindByID(ctx context.Context, id string) (*domain.Playlist, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, name, owner_id, is_public, track_ids, created_at, updated_at
		 FROM playlists WHERE id = $1`, id)
	return scanPlaylist(row)
}

func (r *PlaylistRepo) FindByLibraryID(ctx context.Context, libraryID string) ([]domain.Playlist, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, name, owner_id, is_public, track_ids, created_at, updated_at
		 FROM playlists ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanPlaylists(rows)
}

func (r *PlaylistRepo) FindByUserID(ctx context.Context, userID string) ([]domain.Playlist, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, name, owner_id, is_public, track_ids, created_at, updated_at
		 FROM playlists WHERE owner_id = $1 ORDER BY name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanPlaylists(rows)
}

func (r *PlaylistRepo) Delete(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM playlists WHERE id = $1`, id)
	return err
}

// ReplaceOwnedTracks leaves metadata intact and reconciles heat in the same
// transaction as the track list, even when other clients update the playlist.
func (r *PlaylistRepo) ReplaceOwnedTracks(ctx context.Context, id, ownerID string, trackIDs []string) error {
	_, err := r.UpdateOwned(ctx, id, ownerID, PlaylistChanges{Tracks: func([]string) []string { return trackIDs }})
	return err
}

type PlaylistChanges struct {
	Name     *string
	IsPublic *bool
	// Tracks transforms the current list while the playlist row is locked.
	Tracks func([]string) []string
}

// UpdateOwned serializes read-modify-write operations and reconciles heat before commit.
func (r *PlaylistRepo) UpdateOwned(ctx context.Context, id, ownerID string, changes PlaylistChanges) (bool, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if changes.Name != nil {
		// Match the owner-before-playlist lock order used for name writes.
		if err := LockPlaylistNames(ctx, tx, ownerID); err != nil {
			return false, err
		}
	}
	var stored []byte
	if err := tx.QueryRowContext(ctx, `SELECT track_ids FROM playlists WHERE id = $1 AND owner_id = $2 FOR UPDATE`, id, ownerID).Scan(&stored); err != nil {
		return false, err
	}
	if changes.Name != nil {
		if err := CheckPlaylistName(ctx, tx, ownerID, *changes.Name, id); err != nil {
			return false, err
		}
	}
	if changes.Name != nil || changes.IsPublic != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE playlists SET name = COALESCE($1, name), is_public = COALESCE($2, is_public), updated_at = NOW() WHERE id = $3`, changes.Name, changes.IsPublic, id); err != nil {
			return false, err
		}
	}
	if changes.Tracks == nil {
		return false, tx.Commit()
	}
	var previous []string
	if err := json.Unmarshal(stored, &previous); err != nil {
		return false, err
	}
	trackIDs := changes.Tracks(slices.Clone(previous))
	if slices.Equal(previous, trackIDs) {
		return false, tx.Commit()
	}
	oldIDs := make(map[string]bool, len(previous))
	for _, trackID := range previous {
		oldIDs[trackID] = true
	}
	newIDs := make(map[string]bool, len(trackIDs))
	added := make([]string, 0)
	for _, trackID := range trackIDs {
		if !oldIDs[trackID] && !newIDs[trackID] {
			added = append(added, trackID)
		}
		newIDs[trackID] = true
	}
	var removedKeys []string
	changed := append([]string(nil), added...)
	for trackID := range oldIDs {
		if !newIDs[trackID] {
			changed = append(changed, trackID)
			removedKeys = append(removedKeys, domain.PlaylistDedupeKey(id, trackID))
		}
	}
	if err := lockPlaylistTracks(ctx, tx, ownerID, changed, added); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE playlists SET track_ids = $1, updated_at = NOW() WHERE id = $2`, string(marshalTrackIDs(trackIDs)), id); err != nil {
		return false, err
	}
	if err := reverseMany(ctx, tx, removedKeys); err != nil {
		return false, err
	}
	if err := NewHeatRepo(r.db).AwardPlaylistBatch(ctx, tx, id, ownerID, added); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// AppendPlaylistTracks adds new IDs in request order and keeps the existing order.
func AppendPlaylistTracks(current, added []string) []string {
	seen := make(map[string]bool, len(current)+len(added))
	for _, id := range current {
		seen[id] = true
	}
	for _, id := range added {
		if !seen[id] {
			current = append(current, id)
			seen[id] = true
		}
	}
	return current
}

// Lock all changed tracks in ID order to match heat reversal, and check access
// to the tracks being added. Removed tracks may be missing or inaccessible.
func lockPlaylistTracks(ctx context.Context, tx *sql.Tx, ownerID string, changed, added []string) error {
	if len(changed) == 0 {
		return nil
	}
	var accessible int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE t.id = ANY($2) AND (
			l.owner_id = $3 OR EXISTS (SELECT 1 FROM library_members lm WHERE lm.library_id = l.id
			AND lm.user_id = $3 AND lm.role IN ('owner', 'admin', 'contributor', 'viewer'))
		)) FROM (
			SELECT id, library_id FROM tracks WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE
		) t JOIN libraries l ON l.id = t.library_id`, pq.Array(changed), pq.Array(added), ownerID).Scan(&accessible)
	if err != nil {
		return err
	}
	if accessible != len(added) {
		return ErrPlaylistTrackUnavailable
	}
	return nil
}

// DeleteOwned serializes deletion with creation batches and reverses heat
// before committing, using the track list from the row that was deleted.
func (r *PlaylistRepo) DeleteOwned(ctx context.Context, id, ownerID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var stored []byte
	if err := tx.QueryRowContext(ctx,
		`DELETE FROM playlists WHERE id = $1 AND owner_id = $2 RETURNING track_ids`, id, ownerID).Scan(&stored); err != nil {
		return err
	}
	var ids []string
	if err := json.Unmarshal(stored, &ids); err != nil {
		return err
	}
	keys := make([]string, len(ids))
	for i, trackID := range ids {
		keys[i] = domain.PlaylistDedupeKey(id, trackID)
	}
	if err := reverseMany(ctx, tx, keys); err != nil {
		return err
	}
	return tx.Commit()
}

func scanPlaylist(scanner interface {
	Scan(dest ...interface{}) error
}) (*domain.Playlist, error) {
	var p domain.Playlist
	var trackIDs []byte
	err := scanner.Scan(&p.ID, &p.Name, &p.OwnerID,
		&p.IsPublic, &trackIDs, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	json.Unmarshal(trackIDs, &p.TrackIDs)
	return &p, nil
}

func scanPlaylists(rows *sql.Rows) ([]domain.Playlist, error) {
	var playlists []domain.Playlist
	for rows.Next() {
		p, err := scanPlaylist(rows)
		if err != nil {
			return nil, err
		}
		playlists = append(playlists, *p)
	}
	return playlists, rows.Err()
}
