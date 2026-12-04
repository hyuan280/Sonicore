package repository

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/sonicore/server/internal/core/domain"
)

type PlaylistRepo struct {
	db *sql.DB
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

func (r *PlaylistRepo) Create(ctx context.Context, p *domain.Playlist) error {
	trackIDs := marshalTrackIDs(p.TrackIDs)
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO playlists (id, name, owner_id, is_public, track_ids, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		p.ID, p.Name, p.OwnerID, p.IsPublic, trackIDs, p.CreatedAt, p.UpdatedAt)
	return err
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

func (r *PlaylistRepo) Update(ctx context.Context, p *domain.Playlist) error {
	trackIDs := marshalTrackIDs(p.TrackIDs)
	_, err := r.db.ExecContext(ctx,
		`UPDATE playlists SET name=$1, is_public=$2, track_ids=$3, updated_at=NOW()
		 WHERE id=$4`,
		p.Name, p.IsPublic, trackIDs, p.ID)
	return err
}

func (r *PlaylistRepo) UpdateMetadata(ctx context.Context, p *domain.Playlist) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE playlists SET name=$1, is_public=$2, updated_at=NOW() WHERE id=$3 AND owner_id=$4`,
		p.Name, p.IsPublic, p.ID, p.OwnerID)
	return err
}

func (r *PlaylistRepo) Delete(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM playlists WHERE id = $1`, id)
	return err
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
