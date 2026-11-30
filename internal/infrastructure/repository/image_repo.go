package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/lib/pq"

	"github.com/sonicore/server/internal/core/domain"
)

type ImageRepo struct {
	db *sql.DB
}

func NewImageRepo(db *sql.DB) *ImageRepo {
	return &ImageRepo{db: db}
}

func (r *ImageRepo) Create(ctx context.Context, img *domain.Image) error {
	return insertImage(ctx, r.db, img)
}

func insertImage(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, img *domain.Image) error {
	_, err := exec.ExecContext(ctx,
		`INSERT INTO images (id, library_id, owner_type, owner_id, source, path,
		 format, width, height, size, hash, variants, created_at, updated_at)
		 VALUES ($1,NULLIF($2,''),$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		img.ID, img.LibraryID, img.OwnerType, img.OwnerID, img.Source, img.Path,
		img.Format, img.Width, img.Height, img.Size, img.Hash, img.Variants,
		img.CreatedAt, img.UpdatedAt)
	return err
}

// SaveSelectedTrackCover keeps existing image IDs and switches references to
// already published files. A failed transaction leaves both versions tracked.
func (r *ImageRepo) SaveSelectedTrackCover(ctx context.Context, img *domain.Image, albums []domain.Image, obsolete, published []string, expectedTrackUpdate *time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT cover_image_id FROM tracks WHERE id=$1 AND library_id=$2
		 AND ($3::timestamptz IS NULL OR updated_at=$3) FOR UPDATE`, img.OwnerID, img.LibraryID, expectedTrackUpdate).Scan(&previous); err != nil {
		return err
	}
	if previous.Valid {
		img.ID = previous.String
	} else if err := insertImage(ctx, tx, img); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE images SET manually_selected=TRUE, source=$1, path=$2,
		 format=$3, width=$4, height=$5, size=$6, hash=$7, variants=$8, updated_at=NOW()
		 WHERE id=$9 AND owner_type='track' AND owner_id=$10`, img.Source, img.Path, img.Format, img.Width, img.Height,
		img.Size, img.Hash, img.Variants, img.ID, img.OwnerID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return sql.ErrNoRows
	}
	for _, album := range albums {
		if _, err := tx.ExecContext(ctx, `UPDATE images SET source=$1, path=$2,
			 format=$3, width=$4, height=$5, size=$6, hash=$7, variants=$8, updated_at=NOW()
			 WHERE id=$9 AND owner_type='album'`, album.Source, album.Path, album.Format, album.Width, album.Height,
			album.Size, album.Hash, album.Variants, album.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tracks SET cover_image_id=$1, updated_at=NOW() WHERE id=$2`, img.ID, img.OwnerID); err != nil {
		return err
	}
	if len(obsolete) != 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO obsolete_cover_files(path) SELECT unnest($1::text[]) ON CONFLICT DO NOTHING`, pq.Array(obsolete)); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM obsolete_cover_files WHERE path = ANY($1)`, pq.Array(published)); err != nil {
		return err
	}
	return tx.Commit()
}

// QueueCoverFileCleanup tracks unpublished versions before they reach disk.
// The successful reference switch removes these entries in its transaction.
func (r *ImageRepo) QueueCoverFileCleanup(ctx context.Context, paths []string) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO obsolete_cover_files(path) SELECT unnest($1::text[]) ON CONFLICT DO NOTHING`, pq.Array(paths))
	return err
}

func (r *ImageRepo) ObsoleteCoverFiles(ctx context.Context) ([]string, error) {
	// Allow readers that already resolved a previous image row to open it.
	rows, err := r.db.QueryContext(ctx, `SELECT path FROM obsolete_cover_files WHERE queued_at < NOW() - INTERVAL '5 minutes' ORDER BY queued_at LIMIT 256`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func (r *ImageRepo) CoverFileReferenced(ctx context.Context, path string) (bool, error) {
	var referenced bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM images WHERE path=$1 OR variants @> jsonb_build_array(jsonb_build_object('path', $1::text)))`, path).Scan(&referenced)
	return referenced, err
}

func (r *ImageRepo) FinishCoverFileCleanup(ctx context.Context, path string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM obsolete_cover_files WHERE path=$1`, path)
	return err
}

func (r *ImageRepo) DeferCoverFileCleanup(ctx context.Context, path string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE obsolete_cover_files SET queued_at=NOW() WHERE path=$1`, path)
	return err
}

func (r *ImageRepo) FindTrackCover(ctx context.Context, trackID string) (*domain.Image, error) {
	return scanImageWithSelection(r.db.QueryRowContext(ctx,
		`SELECT id, library_id, owner_type, owner_id, source, path,
		 format, width, height, size, hash, variants, created_at, updated_at, manually_selected
		 FROM images WHERE id = (SELECT cover_image_id FROM tracks WHERE id=$1)`, trackID))
}

func (r *ImageRepo) FindByID(ctx context.Context, id string) (*domain.Image, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, library_id, owner_type, owner_id, source, path,
		 format, width, height, size, hash, variants, created_at, updated_at, manually_selected
		 FROM images WHERE id = $1`, id)
	return scanImageWithSelection(row)
}

func (r *ImageRepo) FindByOwner(ctx context.Context, ownerType, ownerID string) (*domain.Image, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, library_id, owner_type, owner_id, source, path,
		 format, width, height, size, hash, variants, created_at, updated_at
		 FROM images WHERE owner_type = $1 AND owner_id = $2`,
		ownerType, ownerID)
	return scanImage(row)
}

// FindByPath lists image rows of an owner type that reference the given
// path (used to find album rows pointing at a track's original).
func (r *ImageRepo) FindByPath(ctx context.Context, ownerType, path string) ([]domain.Image, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, library_id, owner_type, owner_id, source, path,
		 format, width, height, size, hash, variants, created_at, updated_at
		 FROM images WHERE owner_type = $1 AND path = $2`, ownerType, path)
	if err != nil {
		return nil, err
	}
	return scanImages(rows)
}

func (r *ImageRepo) ListByOwner(ctx context.Context, ownerType, ownerID string) ([]domain.Image, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, library_id, owner_type, owner_id, source, path,
		 format, width, height, size, hash, variants, created_at, updated_at
		 FROM images WHERE owner_type = $1 AND owner_id = $2`, ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	return scanImages(rows)
}

func scanImages(rows *sql.Rows) ([]domain.Image, error) {
	defer rows.Close()
	var out []domain.Image
	for rows.Next() {
		img, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *img)
	}
	return out, rows.Err()
}

// FindOrphans returns image rows whose owning entity no longer exists
// (e.g. a track deleted through a path that did not clean its cover, a crash
// between cleanup steps, or manual database edits). owner_id has no foreign
// key to the entity tables, so orphaned rows cannot be removed by a CASCADE.
func (r *ImageRepo) FindOrphans(ctx context.Context) ([]domain.Image, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, library_id, owner_type, owner_id, source, path,
		 format, width, height, size, hash, variants, created_at, updated_at
		 FROM images
		 WHERE (owner_type = 'track' AND NOT EXISTS (SELECT 1 FROM tracks t WHERE t.id = images.owner_id))
		    OR (owner_type = 'album' AND NOT EXISTS (SELECT 1 FROM albums a WHERE a.id = images.owner_id))
		    OR (owner_type = 'artist' AND NOT EXISTS (SELECT 1 FROM artists ar WHERE ar.id = images.owner_id))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Image
	for rows.Next() {
		img, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *img)
	}
	return out, rows.Err()
}

func (r *ImageRepo) Delete(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM images WHERE id = $1`, id)
	return err
}

// DeleteByOwner removes every image record owned by the given entity
// (owner_type: track/album/artist).
func (r *ImageRepo) DeleteByOwner(ctx context.Context, ownerType, ownerID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM images WHERE owner_type = $1 AND owner_id = $2`, ownerType, ownerID)
	return err
}

// SharedPaths reports which of the given paths are referenced by at least one
// image row outside the excluded set. Used by the orphan sweep so a shared
// file (e.g. an album cover pointing at a live track's original) is never
// removed out from under a still-valid row. excludedIDs is the orphan snapshot:
// rows belonging to those orphans are about to be deleted by the same sweep and
// must not count as a live reference — a path referenced only by snapshot
// orphans is absent from the result and therefore removable (the sweep's
// idempotent os.Remove cleans it up once, regardless of how many orphans
// reference it).
func (r *ImageRepo) SharedPaths(ctx context.Context, paths, excludedIDs []string) (map[string]struct{}, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT path FROM images WHERE path = ANY($1) AND id != ALL($2)
		 UNION
		 SELECT variant->>'path' FROM images
		 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(variants) = 'array' THEN variants ELSE '[]'::jsonb END) AS variant
		 WHERE id != ALL($2) AND variant->>'path' = ANY($1)`,
		pq.Array(paths), pq.Array(append([]string{}, excludedIDs...)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	shared := make(map[string]struct{})
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		shared[p] = struct{}{}
	}
	return shared, rows.Err()
}

// Update refreshes the mutable metadata of an image row (used when a track
// re-extraction changes the bytes behind a shared album cover).
func (r *ImageRepo) Update(ctx context.Context, img *domain.Image) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE images SET format=$1, width=$2, height=$3, size=$4, hash=$5, variants=$6, updated_at=NOW()
		 WHERE id=$7`,
		img.Format, img.Width, img.Height, img.Size, img.Hash, img.Variants, img.ID)
	return err
}

func scanImage(scanner interface {
	Scan(dest ...interface{}) error
}) (*domain.Image, error) {
	return scanImageRow(scanner, false)
}

func scanImageWithSelection(scanner interface{ Scan(...any) error }) (*domain.Image, error) {
	return scanImageRow(scanner, true)
}

func scanImageRow(scanner interface{ Scan(...any) error }, withSelection bool) (*domain.Image, error) {
	var img domain.Image
	var libID sql.NullString
	fields := []any{&img.ID, &libID, &img.OwnerType, &img.OwnerID,
		&img.Source, &img.Path, &img.Format, &img.Width, &img.Height,
		&img.Size, &img.Hash, &img.Variants, &img.CreatedAt, &img.UpdatedAt}
	if withSelection {
		fields = append(fields, &img.ManuallySelected)
	}
	if err := scanner.Scan(fields...); err != nil {
		return nil, err
	}
	img.LibraryID = libID.String
	return &img, nil
}
