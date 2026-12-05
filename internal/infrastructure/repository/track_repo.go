package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/lyrics"
	"github.com/sonicore/server/pkg/utils"
)

type TrackRepo struct {
	db *sql.DB
}

type trackQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func NewTrackRepo(db *sql.DB) *TrackRepo {
	return &TrackRepo{db: db}
}

// trackScanDests returns the scan destinations for the canonical track
// columns. Shared by scanTrack and scanTrackWithExtID so the column order
// cannot drift between the two.
func trackScanDests(t *domain.Track, metadata *sql.NullString, coverID *sql.NullString, extIDs *[]byte) []interface{} {
	return []interface{}{
		&t.ID, &t.LibraryID, &t.Title,
		coverID,
		&t.Duration, &t.BitRate, &t.SampleRate,
		&t.Channels, &t.FilePath, &t.FileSize, &t.FileFormat, &t.AudioCodec, &t.ExternalID, &t.MetadataSource, extIDs, &t.AcoustID,
		&t.Hash, &t.LyricsMask, &t.LyricsOffset, &t.Heat, &t.PlayCount, &t.LastPlayedAt,
		metadata, &t.Version, &t.VersionLabel, &t.CreatedAt, &t.UpdatedAt, &t.TitleSource,
	}
}

// parseExternalIDs decodes a stored external_ids jsonb value into dst,
// treating empty markers ("{}", "null") as "not present". Shared by the track
// scan paths and LoadMergeCandidates so the JSON handling cannot drift.
func parseExternalIDs(extIDs []byte, dst *map[string]string) error {
	if len(extIDs) == 0 || string(extIDs) == "{}" || string(extIDs) == "null" {
		return nil
	}
	if err := json.Unmarshal(extIDs, dst); err != nil {
		return fmt.Errorf("parse external_ids: %w", err)
	}
	return nil
}

// finishTrackScan applies the post-scan decoding shared by scanTrack and
// scanTrackWithExtID.
func finishTrackScan(t *domain.Track, metadata, coverID sql.NullString, extIDs []byte) error {
	if coverID.Valid {
		t.CoverImageID = &coverID.String
	}
	return parseExternalIDs(extIDs, &t.ExternalIDs)
}

func scanTrack(scanner interface {
	Scan(dest ...interface{}) error
}) (*domain.Track, error) {
	var t domain.Track
	var metadata sql.NullString
	var coverID sql.NullString
	var extIDs []byte
	if err := scanner.Scan(trackScanDests(&t, &metadata, &coverID, &extIDs)...); err != nil {
		return nil, err
	}
	if err := finishTrackScan(&t, metadata, coverID, extIDs); err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *TrackRepo) BatchCreate(ctx context.Context, tracks []domain.Track) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO tracks (id, library_id, title,
		 cover_image_id,
		 duration, bit_rate, sample_rate, channels,
		 file_path, file_size, file_format, audio_codec, external_id, metadata_source, external_ids, acoust_id, hash,
		 lyrics_mask, lyrics_offset, heat, play_count, metadata, version, version_label, created_at, updated_at, title_source)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	taStmt, err := tx.PrepareContext(ctx,
		`INSERT INTO track_artists (track_id, artist_id, role, sort_order)
		 VALUES ($1,$2,$3,$4)
		 ON CONFLICT (track_id, artist_id, role) DO NOTHING`)
	if err != nil {
		return err
	}
	defer taStmt.Close()

	talStmt, err := tx.PrepareContext(ctx,
		`INSERT INTO track_albums (track_id, album_id, track_number, disc_number)
		 VALUES ($1,$2,$3,$4)
		 ON CONFLICT (track_id, album_id) DO NOTHING`)
	if err != nil {
		return err
	}
	defer talStmt.Close()

	albumIDs := make(map[string]struct{})
	for _, t := range tracks {
		ext, err := externalIDsArg(t.ExternalIDs)
		if err != nil {
			return err
		}
		_, err = stmt.ExecContext(ctx, t.ID, t.LibraryID, t.Title,
			t.CoverImageID,
			t.Duration, t.BitRate, t.SampleRate, t.Channels,
			t.FilePath, t.FileSize, t.FileFormat, t.AudioCodec, t.ExternalID, sourceOrDefault(t.MetadataSource), ext, t.AcoustID, t.Hash,
			t.LyricsMask, t.LyricsOffset, t.Heat, t.PlayCount, t.Metadata, t.Version, t.VersionLabel, t.CreatedAt, t.UpdatedAt, t.TitleSource)
		if err != nil {
			return err
		}
		for i, ta := range t.Artists {
			sortOrder := ta.SortOrder
			if sortOrder == 0 {
				sortOrder = i
			}
			_, err = taStmt.ExecContext(ctx, t.ID, ta.ArtistID, ta.Role, sortOrder)
			if err != nil {
				return err
			}
		}
		for _, tal := range t.Albums {
			albumIDs[tal.AlbumID] = struct{}{}
			_, err = talStmt.ExecContext(ctx, t.ID, tal.AlbumID, tal.TrackNumber, tal.DiscNumber)
			if err != nil {
				return err
			}
		}
	}

	if len(albumIDs) > 0 {
		ids := make([]string, 0, len(albumIDs))
		for id := range albumIDs {
			ids = append(ids, id)
		}
		if err := updateAlbumStats(ctx, tx, ids); err != nil {
			return err
		}
	}

	return tx.Commit()
}

const trackAlbumOrder = `ta.sort_order NULLS LAST, ta.disc_number, ta.track_number, ta.album_id`

func (r *TrackRepo) LoadTrackAlbums(ctx context.Context, trackID string) ([]*domain.TrackAlbum, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT ta.track_id, ta.album_id, ta.track_number, ta.disc_number,
		 al.title, al.cover_image_id, al.year, al.genre
		 FROM track_albums ta
		 JOIN albums al ON al.id = ta.album_id
		 WHERE ta.track_id = $1
		 ORDER BY `+trackAlbumOrder, trackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var albums []*domain.TrackAlbum
	for rows.Next() {
		var tal domain.TrackAlbum
		var album domain.Album
		if err := rows.Scan(&tal.TrackID, &tal.AlbumID, &tal.TrackNumber, &tal.DiscNumber,
			&album.Title, &album.CoverImageID, &album.Year, &album.Genre); err != nil {
			return nil, err
		}
		tal.Album = &album
		albums = append(albums, &tal)
	}
	return albums, rows.Err()
}

func (r *TrackRepo) LoadTrackAlbumsBulk(ctx context.Context, trackIDs []string) (map[string][]*domain.TrackAlbum, error) {
	return loadTrackAlbumsBulk(ctx, r.db, trackIDs)
}

func loadTrackAlbumsBulk(ctx context.Context, db trackQueryer, trackIDs []string) (map[string][]*domain.TrackAlbum, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT ta.track_id, ta.album_id, ta.track_number, ta.disc_number,
		 al.title, al.cover_image_id, al.year, al.genre
		 FROM track_albums ta
		 JOIN albums al ON al.id = ta.album_id
		 WHERE ta.track_id = ANY($1)
		 ORDER BY ta.track_id, `+trackAlbumOrder, pq.Array(trackIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[string][]*domain.TrackAlbum)
	for rows.Next() {
		var tal domain.TrackAlbum
		var album domain.Album
		if err := rows.Scan(&tal.TrackID, &tal.AlbumID, &tal.TrackNumber, &tal.DiscNumber,
			&album.Title, &album.CoverImageID, &album.Year, &album.Genre); err != nil {
			return nil, err
		}
		tal.Album = &album
		result[tal.TrackID] = append(result[tal.TrackID], &tal)
	}
	return result, rows.Err()
}

func (r *TrackRepo) FindByID(ctx context.Context, id string) (*domain.Track, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, library_id, title,
		 cover_image_id,
		 duration, bit_rate, sample_rate, channels,
		 file_path, file_size, file_format, audio_codec, external_id, metadata_source, external_ids, acoust_id, hash,
		 lyrics_mask, lyrics_offset, heat, play_count, last_played_at, metadata, version, version_label, created_at, updated_at, title_source
		 FROM tracks WHERE id = $1`, id)
	t, err := scanTrack(row)
	if err != nil {
		return nil, err
	}
	t.Albums, err = r.LoadTrackAlbums(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	t.Artists, err = r.LoadTrackArtists(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if len(t.Artists) > 0 {
		t.Artist = t.Artists[0].Artist
	}
	return t, nil
}

// TrackHasBasicMeta reports whether the track has at least the minimum
// metadata fields (title, one non-Unknown artist, one non-Unknown album)
// so callers can skip source lookups when the DB is already complete.
func (r *TrackRepo) TrackHasBasicMeta(ctx context.Context, trackID string) (bool, error) {
	track, err := r.FindByID(ctx, trackID)
	if err != nil {
		return false, fmt.Errorf("TrackHasBasicMeta: FindByID(%s): %w", trackID, err)
	}
	return r.trackHasBasicMeta(track), nil
}

// trackHasBasicMeta checks an already-loaded track for basic metadata.
// All associated artists must be non-Unknown; at least one album must be
// non-Unknown.
func (r *TrackRepo) trackHasBasicMeta(track *domain.Track) bool {
	if track.Title == "" {
		return false
	}
	if len(track.Artists) == 0 {
		return false
	}
	for _, ta := range track.Artists {
		if ta.Artist == nil || ta.Artist.Name == "" || ta.Artist.Name == domain.UnknownArtistName {
			return false
		}
	}
	for _, tal := range track.Albums {
		if tal.Album != nil && tal.Album.Title != "" && tal.Album.Title != domain.UnknownAlbumName {
			return true
		}
	}
	return false
}

func (r *TrackRepo) FindByIDs(ctx context.Context, ids []string) ([]*domain.Track, error) {
	return findTracksByIDs(ctx, r.db, ids)
}

func findTracksByIDs(ctx context.Context, db trackQueryer, ids []string) ([]*domain.Track, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx,
		`SELECT id, library_id, title,
		 cover_image_id,
		 duration, bit_rate, sample_rate, channels,
		 file_path, file_size, file_format, audio_codec, external_id, metadata_source, external_ids, acoust_id, hash,
		 lyrics_mask, lyrics_offset, heat, play_count, last_played_at, metadata, version, version_label, created_at, updated_at, title_source
		 FROM tracks WHERE id = ANY($1)`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*domain.Track
	for rows.Next() {
		t, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	// Bulk-load track_albums and track_artists
	trackAlbums, err := loadTrackAlbumsBulk(ctx, db, ids)
	if err != nil {
		return nil, err
	}
	trackArtists, err := loadTrackArtistsBulk(ctx, db, ids)
	if err != nil {
		return nil, err
	}
	for _, t := range list {
		t.Albums = trackAlbums[t.ID]
		t.Artists = trackArtists[t.ID]
		if len(t.Artists) > 0 {
			t.Artist = t.Artists[0].Artist
		}
	}
	return list, nil
}

type trackArtistRow struct {
	TrackID        string
	ArtistID       string
	Role           string
	SortOrder      int
	Name           string
	ExternalID     string
	MetadataSource string
}

func (r *TrackRepo) LoadTrackArtists(ctx context.Context, trackID string) ([]*domain.TrackArtist, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT ta.track_id, ta.artist_id, ta.role, ta.sort_order, a.name, a.external_id, a.metadata_source
		 FROM track_artists ta
		 JOIN artists a ON a.id = ta.artist_id
		 WHERE ta.track_id = $1
		 ORDER BY ta.sort_order`, trackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artists []*domain.TrackArtist
	for rows.Next() {
		var row trackArtistRow
		if err := rows.Scan(&row.TrackID, &row.ArtistID, &row.Role, &row.SortOrder, &row.Name, &row.ExternalID, &row.MetadataSource); err != nil {
			return nil, err
		}
		artists = append(artists, &domain.TrackArtist{
			TrackID:   row.TrackID,
			ArtistID:  row.ArtistID,
			Role:      row.Role,
			SortOrder: row.SortOrder,
			Artist:    &domain.Artist{ID: row.ArtistID, Name: row.Name, ExternalID: row.ExternalID, MetadataSource: row.MetadataSource},
		})
	}
	return artists, rows.Err()
}

func (r *TrackRepo) LoadTrackArtistsBulk(ctx context.Context, trackIDs []string) (map[string][]*domain.TrackArtist, error) {
	return loadTrackArtistsBulk(ctx, r.db, trackIDs)
}

func loadTrackArtistsBulk(ctx context.Context, db trackQueryer, trackIDs []string) (map[string][]*domain.TrackArtist, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT ta.track_id, ta.artist_id, ta.role, ta.sort_order, a.name, a.external_id, a.metadata_source
		 FROM track_artists ta
		 JOIN artists a ON a.id = ta.artist_id
		 WHERE ta.track_id = ANY($1)
		 ORDER BY ta.track_id, ta.sort_order`, pq.Array(trackIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[string][]*domain.TrackArtist)
	for rows.Next() {
		var row trackArtistRow
		if err := rows.Scan(&row.TrackID, &row.ArtistID, &row.Role, &row.SortOrder, &row.Name, &row.ExternalID, &row.MetadataSource); err != nil {
			return nil, err
		}
		result[row.TrackID] = append(result[row.TrackID], &domain.TrackArtist{
			TrackID:   row.TrackID,
			ArtistID:  row.ArtistID,
			Role:      row.Role,
			SortOrder: row.SortOrder,
			Artist:    &domain.Artist{ID: row.ArtistID, Name: row.Name, ExternalID: row.ExternalID, MetadataSource: row.MetadataSource},
		})
	}
	return result, rows.Err()
}

func (r *TrackRepo) FindByLibraryID(ctx context.Context, libraryIDs ...string) ([]domain.Track, error) {
	return r.findByLibrary(ctx, libraryIDs, ManagedTrackFilters{})
}

type ManagedTrackFilters struct {
	Sources       []string
	NoSource      bool
	MissingLyrics bool
	MissingCover  bool
	MissingArtist bool
	MissingAlbum  bool
}

func (r *TrackRepo) FindManagedByLibrary(ctx context.Context, libraryID string, filters ManagedTrackFilters) ([]domain.Track, error) {
	return r.findByLibrary(ctx, []string{libraryID}, filters)
}

func (r *TrackRepo) findByLibrary(ctx context.Context, libraryIDs []string, filters ManagedTrackFilters) ([]domain.Track, error) {
	if len(libraryIDs) == 0 {
		return nil, nil
	}
	query := `SELECT id, library_id, title,
		 cover_image_id,
		 duration, bit_rate, sample_rate, channels,
		 file_path, file_size, file_format, audio_codec, external_id, metadata_source, external_ids, acoust_id, hash,
		 lyrics_mask, lyrics_offset, heat, play_count, last_played_at, metadata, version, version_label, created_at, updated_at, title_source
		 FROM tracks WHERE library_id = ANY($1)`
	args := []any{pq.Array(libraryIDs)}
	if filters.NoSource || len(filters.Sources) > 0 {
		// The local user namespace is a fallback, not an external data source.
		// An external identity can be stored as either the primary ID or an alias.
		sources := `SELECT metadata_source AS source WHERE external_id <> ''
			UNION ALL
			SELECT key FROM jsonb_each_text(NULLIF(external_ids, 'null'::jsonb)) WHERE value <> ''`
		available := `SELECT 1 FROM (` + sources + `) AS identities WHERE source NOT IN ('', $2)`
		args = append(args, utils.DefaultSource)
		var matches []string
		if filters.NoSource {
			matches = append(matches, `NOT EXISTS (`+available+`)`)
		}
		if len(filters.Sources) > 0 {
			matches = append(matches, `EXISTS (`+available+` AND source = ANY($3))`)
			args = append(args, pq.Array(filters.Sources))
		}
		query += ` AND (` + strings.Join(matches, ` OR `) + `)`
	}
	if filters.MissingLyrics {
		query += ` AND lyrics_mask = 0`
	}
	if filters.MissingCover {
		query += ` AND cover_image_id IS NULL`
	}
	if filters.MissingArtist {
		args = append(args, domain.UnknownArtistName)
		// Match the list: show performers when present, otherwise all credits.
		query += fmt.Sprintf(` AND NOT EXISTS (
			SELECT 1 FROM track_artists ta JOIN artists a ON a.id = ta.artist_id
			WHERE ta.track_id = tracks.id AND BTRIM(a.name) NOT IN ('', $%d)
			AND (ta.role = 'performer' OR NOT EXISTS (
				SELECT 1 FROM track_artists performer
				WHERE performer.track_id = tracks.id AND performer.role = 'performer'
			))
		)`, len(args))
	}
	if filters.MissingAlbum {
		args = append(args, domain.UnknownAlbumName)
		query += fmt.Sprintf(` AND COALESCE((
			SELECT BTRIM(a.title) FROM track_albums ta JOIN albums a ON a.id = ta.album_id
			WHERE ta.track_id = tracks.id ORDER BY %s LIMIT 1
		), '') IN ('', $%d)`, trackAlbumOrder, len(args))
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tracks []domain.Track
	for rows.Next() {
		t, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, *t)
	}
	return tracks, rows.Err()
}

func (r *TrackRepo) FindByAlbumID(ctx context.Context, albumID string) ([]domain.Track, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT t.id, t.library_id, t.title,
		 t.cover_image_id,
		 t.duration, t.bit_rate, t.sample_rate, t.channels,
		 t.file_path, t.file_size, t.file_format, t.audio_codec, t.external_id, t.metadata_source, t.external_ids, t.acoust_id, t.hash,
		 t.lyrics_mask, t.lyrics_offset, t.heat, t.play_count, t.last_played_at, t.metadata, t.version, t.version_label, t.created_at, t.updated_at, t.title_source
		 FROM tracks t
		 INNER JOIN track_albums ta ON ta.track_id = t.id
		 WHERE ta.album_id = $1
		 ORDER BY ta.disc_number, ta.track_number`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tracks []domain.Track
	for rows.Next() {
		t, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, *t)
	}
	return tracks, rows.Err()
}

const artistTrackColumns = `t.id, t.library_id, t.title,
		 t.cover_image_id,
		 t.duration, t.bit_rate, t.sample_rate, t.channels,
		 t.file_path, t.file_size, t.file_format, t.audio_codec, t.external_id, t.metadata_source, t.external_ids, t.acoust_id, t.hash,
		 t.lyrics_mask, t.lyrics_offset, t.heat, t.play_count, t.last_played_at, t.metadata, t.version, t.version_label, t.created_at, t.updated_at, t.title_source`

// Rank only credited, accessible tracks within each library's version group.
// Standalone tracks (and tracks without a group identity) remain independent.
const artistTrackCandidates = `WITH ranked_artist_tracks AS (
		 SELECT ta.artist_id, t.id,
		        row_number() OVER (PARTITION BY ta.artist_id, t.library_id, t.metadata_source, t.external_id,
		          CASE WHEN t.version < 1 OR t.external_id = '' THEN t.id END
		          ORDER BY t.version, t.id) AS rank
		 FROM tracks t
		 JOIN (SELECT DISTINCT artist_id, track_id FROM track_artists`

const artistTrackRepresentatives = `) ta ON ta.track_id = t.id
		 WHERE EXISTS (SELECT 1 FROM library_members lm WHERE lm.library_id = t.library_id AND lm.user_id = $1)
		 ), artist_tracks AS (
		   SELECT artist_id, id FROM ranked_artist_tracks WHERE rank = 1
		 ) `

const artistDetailTracks = artistTrackCandidates + ` WHERE artist_id = $2` + artistTrackRepresentatives

const artistTrackCredits = ` FROM artist_tracks r
		 JOIN track_artists ta ON ta.track_id = r.id AND ta.artist_id = r.artist_id`

// TrackMetricOrder returns a SQL order prefix for queries using the tracks alias t.
func TrackMetricOrder(sortBy string) string {
	switch sortBy {
	case "heat":
		return "t.heat DESC, "
	case "plays":
		return "t.play_count DESC, "
	case "recent":
		return "t.last_played_at DESC NULLS LAST, "
	default:
		return ""
	}
}

// FindAccessibleArtistTracks returns a page of the artist's representative tracks.
func (r *TrackRepo) FindAccessibleArtistTracks(ctx context.Context, artistID, userID string, page, perPage int, sortBy string) ([]domain.Track, int, []string, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, 0, nil, err
	}
	defer tx.Rollback()

	var total int
	var roles []string
	if err := tx.QueryRowContext(ctx, artistDetailTracks+`SELECT COUNT(DISTINCT r.id),
		 array_agg(DISTINCT ta.role ORDER BY ta.role)`+artistTrackCredits, userID, artistID).
		Scan(&total, pq.Array(&roles)); err != nil {
		return nil, 0, nil, err
	}
	if total == 0 || page-1 > (total-1)/perPage {
		return nil, total, roles, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, artistDetailTracks+`SELECT `+artistTrackColumns+`
		 FROM artist_tracks r JOIN tracks t ON t.id = r.id
		 ORDER BY `+TrackMetricOrder(sortBy)+`t.title, t.id LIMIT $3 OFFSET $4`, userID, artistID, perPage, (page-1)*perPage)
	if err != nil {
		return nil, 0, nil, err
	}
	defer rows.Close()
	var tracks []domain.Track
	for rows.Next() {
		track, err := scanTrack(rows)
		if err != nil {
			return nil, 0, nil, err
		}
		tracks = append(tracks, *track)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, nil, err
	}
	return tracks, total, roles, tx.Commit()
}

// FindAccessibleArtistQueue reads queue membership and playback metadata in one statement snapshot.
func (r *TrackRepo) FindAccessibleArtistQueue(ctx context.Context, artistID, userID, sortBy string) ([]json.RawMessage, error) {
	rows, err := r.db.QueryContext(ctx, artistDetailTracks+`SELECT jsonb_strip_nulls(jsonb_build_object(
		 'id', t.id, 'title', t.title, 'duration', t.duration,
		 'suffix', COALESCE(NULLIF(t.file_format, ''), 'mp3'), 'cover_image_id', t.cover_image_id,
		 'version', t.version, 'version_label', t.version_label,
		 'artists', COALESCE((
		   SELECT jsonb_agg(jsonb_build_object('artist_id', ta.artist_id, 'name', a.name, 'role', ta.role)
		     ORDER BY ta.sort_order, ta.artist_id, ta.role)
		   FROM track_artists ta JOIN artists a ON a.id = ta.artist_id WHERE ta.track_id = t.id
		 ), '[]'::jsonb),
		 'albums', COALESCE((
		   SELECT jsonb_agg(jsonb_build_object('id', ta.album_id, 'title', al.title,
		     'cover_image_id', al.cover_image_id, 'track', ta.track_number, 'disc_number', ta.disc_number)
		     ORDER BY `+trackAlbumOrder+`)
		   FROM track_albums ta JOIN albums al ON al.id = ta.album_id WHERE ta.track_id = t.id
		 ), '[]'::jsonb),
		 'versions', (
		   SELECT jsonb_agg(jsonb_build_object('id', v.id, 'version', v.version,
		     'version_label', v.version_label, 'suffix', v.file_format, 'bit_rate', v.bit_rate,
		     'duration', v.duration, 'library_id', v.library_id) ORDER BY v.version, v.id)
		   FROM tracks v
		   WHERE t.version >= 1 AND t.external_id <> '' AND v.id <> t.id AND v.version >= 1
		     AND v.metadata_source = t.metadata_source AND v.external_id = t.external_id
		     AND EXISTS (SELECT 1 FROM library_members lm WHERE lm.library_id = v.library_id AND lm.user_id = $1)
		 )
		 )) FROM artist_tracks r JOIN tracks t ON t.id = r.id
		 ORDER BY `+TrackMetricOrder(sortBy)+`t.title, t.id`, userID, artistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tracks := make([]json.RawMessage, 0)
	for rows.Next() {
		var track []byte
		if err := rows.Scan(&track); err != nil {
			return nil, err
		}
		tracks = append(tracks, json.RawMessage(track))
	}
	return tracks, rows.Err()
}

func (r *TrackRepo) FindByArtistID(ctx context.Context, artistID string) ([]domain.Track, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+artistTrackColumns+`
		 FROM tracks t
		 INNER JOIN track_artists ta ON ta.track_id = t.id
		 WHERE ta.artist_id = $1`, artistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var trackIDs []string
	var tracks []domain.Track
	for rows.Next() {
		t, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		trackIDs = append(trackIDs, t.ID)
		tracks = append(tracks, *t)
	}

	if len(trackIDs) > 0 {
		tas, _ := r.LoadTrackArtistsBulk(ctx, trackIDs)
		albums, _ := r.LoadTrackAlbumsBulk(ctx, trackIDs)
		for i := range tracks {
			tracks[i].Artists = tas[tracks[i].ID]
			tracks[i].Albums = albums[tracks[i].ID]
		}
	}
	return tracks, rows.Err()
}

func (r *TrackRepo) FindByHash(ctx context.Context, hash string) (*domain.Track, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, library_id, title,
		 cover_image_id,
		 duration, bit_rate, sample_rate, channels,
		 file_path, file_size, file_format, audio_codec, external_id, metadata_source, external_ids, acoust_id, hash,
		 lyrics_mask, lyrics_offset, heat, play_count, last_played_at, metadata, version, version_label, created_at, updated_at, title_source
		 FROM tracks WHERE hash = $1`, hash)
	return scanTrack(row)
}

func (r *TrackRepo) Update(ctx context.Context, track *domain.Track) error {
	return r.update(ctx, track, true, nil)
}

func (r *TrackRepo) UpdateWithoutTitle(ctx context.Context, track *domain.Track) error {
	return r.update(ctx, track, false, nil)
}

// SaveUserCorrection writes a prepared edit in the caller's transaction.
// Nil associations leave the existing links intact.
func (r *TrackRepo) SaveUserCorrection(ctx context.Context, tx *sql.Tx, track, previous *domain.Track, correction *UserMetadata, writeTitle bool, artists []*domain.TrackArtist, albums []*domain.TrackAlbum) error {
	identityChanged := track.ExternalID != previous.ExternalID || sourceOrDefault(track.MetadataSource) != sourceOrDefault(previous.MetadataSource)
	if identityChanged {
		track.Version = 0
	}
	if err := updateTrack(ctx, tx, track, writeTitle, previous); err != nil {
		return err
	}
	if identityChanged {
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_version_groups WHERE track_id = $1`, track.ID); err != nil {
			return err
		}
		if err := invalidateAutomaticCover(ctx, tx, track.ID); err != nil {
			return err
		}
	}
	if artists != nil {
		if err := replaceTrackArtists(ctx, tx, track.ID, artists); err != nil {
			return err
		}
	}
	if albums != nil {
		if err := replaceTrackAlbumsOrdered(ctx, tx, track.ID, albums, true); err != nil {
			return err
		}
	}
	return upsertUserCorrection(ctx, tx, correction)
}

// The cover foreign keys clear the pointers on deletion. Retire album
// covers that borrow this original: a new automatic cover can reuse its path.
// Queue files in the same transaction for reference-aware cleanup.
func invalidateAutomaticCover(ctx context.Context, tx *sql.Tx, trackID string) error {
	_, err := tx.ExecContext(ctx, `WITH automatic AS (
		SELECT i.id, i.path FROM images i JOIN tracks t ON t.cover_image_id = i.id
		WHERE t.id = $1 AND i.owner_type = 'track'
		  AND i.owner_id = t.id AND NOT i.manually_selected
		  AND regexp_replace(i.path, '^.*/', '') <> ('edit_' || i.id || '.jpg')
	), removed AS (
		DELETE FROM images i USING automatic c
		WHERE i.id = c.id OR (i.owner_type = 'album' AND i.path = c.path AND NOT i.manually_selected)
		RETURNING i.path, i.variants
	), paths AS (
		SELECT path FROM removed
		UNION SELECT variant->>'path' FROM removed,
			jsonb_array_elements(COALESCE(NULLIF(variants, 'null'::jsonb), '[]'::jsonb)) AS variant
	)
	INSERT INTO obsolete_cover_files(path) SELECT path FROM paths WHERE path <> '' ON CONFLICT DO NOTHING`, trackID)
	return err
}

// BorrowedCoverAlbumIDs returns the albums whose automatic covers borrow
// the track's original, so a save can lock them along with its other albums.
func BorrowedCoverAlbumIDs(ctx context.Context, tx *sql.Tx, trackID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id FROM tracks t
		JOIN images original ON original.id = t.cover_image_id
		JOIN images borrowed ON borrowed.path = original.path AND borrowed.owner_type = 'album'
		JOIN albums a ON a.cover_image_id = borrowed.id WHERE t.id = $1`, trackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *TrackRepo) UpdateFromScan(ctx context.Context, track, previous *domain.Track) error {
	next := *track
	if next.Hash != previous.Hash {
		// Labels describe the file; let version resolution derive a fresh one.
		next.VersionLabel = ""
	}
	if scanChangesIdentity(&next, previous) {
		next.Version = 0
	}
	if err := r.update(ctx, &next, next.Title != previous.Title || next.TitleSource != previous.TitleSource, previous); err != nil {
		return err
	}
	*track = next
	return nil
}

func scanChangesIdentity(track, previous *domain.Track) bool {
	return previous != nil &&
		(track.ExternalID != previous.ExternalID ||
			(track.ExternalID != "" && sourceOrDefault(track.MetadataSource) != sourceOrDefault(previous.MetadataSource)))
}

func (r *TrackRepo) update(ctx context.Context, track *domain.Track, writeTitle bool, previous *domain.Track) error {
	fileReplaced := previous != nil && track.Hash != previous.Hash
	guardAlbumChange := previous != nil && !fileReplaced && len(track.Albums) > 0
	var opts *sql.TxOptions
	if guardAlbumChange {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := r.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guardAlbumChange {
		var ids []string
		for _, links := range [][]*domain.TrackAlbum{previous.Albums, track.Albums} {
			for _, link := range links {
				ids = append(ids, link.AlbumID)
			}
		}
		// Manual saves take album locks before writing the track and its links.
		if err := LockAlbumsForUpdate(ctx, tx, ids); err != nil {
			return err
		}
	}
	if err := updateTrack(ctx, tx, track, writeTitle, previous); err != nil {
		return err
	}
	if guardAlbumChange {
		// The track update serializes competing writes, including saves when
		// the scan expected no old album. Read the links in a fresh statement.
		matches, err := scanAlbumLinksMatch(ctx, tx, track.ID, previous.Albums)
		if err != nil {
			return err
		}
		if !matches {
			track.Albums = nil // signal that the proposed links were not saved
		}
	}
	// Detach before group synchronization can restore the previous identity.
	if scanChangesIdentity(track, previous) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_version_groups WHERE track_id = $1`, track.ID); err != nil {
			return err
		}
	}
	// A different file at the same path gets fresh links. Commit them with
	// the new hash so a failed rebuild can retry.
	if fileReplaced {
		if err := replaceTrackArtists(ctx, tx, track.ID, track.Artists); err != nil {
			return err
		}
	}
	if fileReplaced || len(track.Albums) > 0 {
		if err := replaceTrackAlbums(ctx, tx, track.ID, track.Albums); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scanAlbumLinksMatch(ctx context.Context, tx *sql.Tx, trackID string, expected []*domain.TrackAlbum) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT ta.album_id, ta.track_number, ta.disc_number, al.title
		FROM track_albums ta JOIN albums al ON al.id = ta.album_id WHERE ta.track_id = $1`, trackID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	byID := make(map[string]*domain.TrackAlbum, len(expected))
	for _, link := range expected {
		byID[link.AlbumID] = link
	}
	matches := true
	for rows.Next() {
		var id, title string
		var trackNumber, discNumber int
		if err := rows.Scan(&id, &trackNumber, &discNumber, &title); err != nil {
			return false, err
		}
		link := byID[id]
		if link == nil || link.TrackNumber != trackNumber || link.DiscNumber != discNumber ||
			(link.Album != nil && link.Album.Title != title) {
			matches = false
		}
		delete(byID, id)
	}
	return matches && len(byID) == 0, rows.Err()
}

func updateTrack(ctx context.Context, tx *sql.Tx, track *domain.Track, writeTitle bool, previous *domain.Track) error {
	ext, err := externalIDsArg(track.ExternalIDs)
	if err != nil {
		return err
	}
	// Scanner/metadata snapshots must not clear a saved user slot or overwrite
	// the offset edited through UpdateLyricsOffset. Cover changes also have
	// dedicated writes so a stale track snapshot cannot undo a manual save.
	query := `UPDATE tracks SET duration=$1, bit_rate=$2, sample_rate=$3, channels=$4,
		 file_path=$5, file_size=$6, file_format=$7, audio_codec=$8, external_id=$9, metadata_source=$10, external_ids=$11, acoust_id=$12,
		 hash=$13, lyrics_mask=($14::smallint & ~$19::smallint) | (lyrics_mask & $19::smallint),
		 metadata=$15, version=$16, version_label=$17, updated_at=NOW()`
	args := []any{
		track.Duration, track.BitRate, track.SampleRate, track.Channels,
		track.FilePath, track.FileSize, track.FileFormat, track.AudioCodec, track.ExternalID, sourceOrDefault(track.MetadataSource), ext, track.AcoustID,
		track.Hash, track.LyricsMask, track.Metadata, track.Version, track.VersionLabel, track.ID, lyrics.PriorityBit(lyrics.PriorityUser),
	}
	if writeTitle {
		query += `, title=$20, title_source=$21`
		args = append(args, track.Title, track.TitleSource)
	}
	query += ` WHERE id=$18`
	if previous != nil && writeTitle {
		query += ` AND title=$22 AND title_source=$23 AND hash=$24`
		args = append(args, previous.Title, previous.TitleSource, previous.Hash)
	} else if previous != nil && track.Hash != previous.Hash {
		query += ` AND hash=$20`
		args = append(args, previous.Hash)
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		if previous != nil && (writeTitle || track.Hash != previous.Hash) {
			return fmt.Errorf("track %s changed before the metadata update", track.ID)
		}
		return sql.ErrNoRows
	}

	return nil
}

// SetCoverImage points a track at its images row without touching related
// tables. Safe to call before the track row exists (no-op, the create path
// persists the in-memory value) and from the on-demand cover restore path.
func (r *TrackRepo) SetCoverImage(ctx context.Context, trackID, imageID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE tracks SET cover_image_id=$1, updated_at=NOW() WHERE id=$2`,
		imageID, trackID)
	return err
}

func (r *TrackRepo) Exists(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tracks WHERE id=$1)`, id).Scan(&exists)
	return exists, err
}

func (r *TrackRepo) UpdateLyricsOffset(ctx context.Context, trackID string, offset float64) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE tracks SET lyrics_offset=$1, updated_at=NOW() WHERE id=$2`,
		offset, trackID)
	return err
}

type TrackLyrics struct {
	ID, LibraryID string
	Mask          int
	Offset        float64
}

func (r *TrackRepo) FindLyrics(ctx context.Context, trackID string) (TrackLyrics, error) {
	var state TrackLyrics
	err := r.db.QueryRowContext(ctx, `SELECT id, library_id, lyrics_mask, lyrics_offset
		FROM tracks WHERE id=$1`, trackID).
		Scan(&state.ID, &state.LibraryID, &state.Mask, &state.Offset)
	return state, err
}

// MarkUserLyrics registers the source before the staged file is published.
func (r *TrackRepo) MarkUserLyrics(ctx context.Context, trackID string) (bool, error) {
	result, err := r.db.ExecContext(ctx,
		`UPDATE tracks SET lyrics_mask=lyrics_mask | $1::smallint WHERE id=$2 AND (lyrics_mask & $1::smallint)=0`,
		lyrics.PriorityBit(lyrics.PriorityUser), trackID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 0 {
		return count != 0, err
	}
	return false, r.CheckLyricsTrack(ctx, trackID)
}

func (r *TrackRepo) CheckLyricsTrack(ctx context.Context, trackID string) error {
	var exists int
	return r.db.QueryRowContext(ctx, `SELECT 1 FROM tracks WHERE id=$1`, trackID).Scan(&exists)
}

func (r *TrackRepo) UnmarkUserLyrics(ctx context.Context, trackID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE tracks SET lyrics_mask=lyrics_mask & ~$1::smallint WHERE id=$2`,
		lyrics.PriorityBit(lyrics.PriorityUser), trackID)
	return err
}

func (r *TrackRepo) DeleteByFilePath(ctx context.Context, path, libraryID string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx,
		`DELETE FROM tracks WHERE file_path = $1 AND library_id = $2 RETURNING id`, path, libraryID).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

// FindIDByFilePath resolves the track id for a path without deleting the
// row (used to gate cover cleanup before the track row is removed).
func (r *TrackRepo) FindIDByFilePath(ctx context.Context, path, libraryID string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM tracks WHERE file_path = $1 AND library_id = $2`, path, libraryID).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

// DeleteByID removes a track row by id.
func (r *TrackRepo) DeleteByID(ctx context.Context, trackID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM tracks WHERE id = $1`, trackID)
	return err
}

// DeleteWithCoverCleanup removes a missing track and records its image paths
// in the same transaction, before dropping the image rows.
func (r *TrackRepo) DeleteWithCoverCleanup(ctx context.Context, trackID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM tracks WHERE id=$1`, trackID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM images
		WHERE (owner_type='track' AND owner_id=$1)
		   OR (owner_type='album' AND path IN (SELECT path FROM images WHERE owner_type='track' AND owner_id=$1))
		RETURNING path, variants
	), paths AS (
		SELECT path FROM removed
		UNION SELECT variant->>'path' FROM removed,
			jsonb_array_elements(COALESCE(NULLIF(variants, 'null'::jsonb), '[]'::jsonb)) AS variant
	)
	INSERT INTO obsolete_cover_files(path) SELECT path FROM paths WHERE path <> '' ON CONFLICT DO NOTHING`, trackID); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *TrackRepo) ReplaceTrackArtists(ctx context.Context, trackID string, artists []*domain.TrackArtist) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceTrackArtists(ctx, tx, trackID, artists); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceTrackArtists(ctx context.Context, tx *sql.Tx, trackID string, artists []*domain.TrackArtist) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM track_artists WHERE track_id = $1`, trackID)
	if err != nil {
		return err
	}

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO track_artists (track_id, artist_id, role, sort_order)
		 VALUES ($1,$2,$3,$4)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i, ta := range artists {
		sortOrder := ta.SortOrder
		if sortOrder == 0 {
			sortOrder = i
		}
		_, err = stmt.ExecContext(ctx, trackID, ta.ArtistID, ta.Role, sortOrder)
		if err != nil {
			return err
		}
	}

	return nil
}

// CommitReidentification applies the prepared result and clears the user's
// cached correction only if all track writes succeed. Nil links retain the
// existing associations; an empty non-nil slice clears them.
func (r *TrackRepo) CommitReidentification(ctx context.Context, track, previous *domain.Track, artists []*domain.TrackArtist, albums []*domain.TrackAlbum, userID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := updateTrack(ctx, tx, track, true, previous); err != nil {
		return err
	}
	if artists != nil {
		if err := replaceTrackArtists(ctx, tx, track.ID, artists); err != nil {
			return err
		}
	}
	if albums != nil {
		if err := replaceTrackAlbums(ctx, tx, track.ID, albums); err != nil {
			return err
		}
	}
	if track.ExternalID != previous.ExternalID || track.MetadataSource != previous.MetadataSource {
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_version_groups WHERE track_id=$1`, track.ID); err != nil {
			return err
		}
	}
	if track.Hash != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_metadata WHERE user_id=$1 AND file_hash=$2`, userID, track.Hash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *TrackRepo) ReplaceTrackAlbums(ctx context.Context, trackID string, albums []*domain.TrackAlbum) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceTrackAlbums(ctx, tx, trackID, albums); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceTrackAlbums(ctx context.Context, tx *sql.Tx, trackID string, albums []*domain.TrackAlbum) error {
	return replaceTrackAlbumsOrdered(ctx, tx, trackID, albums, false)
}

func replaceTrackAlbumsOrdered(ctx context.Context, tx *sql.Tx, trackID string, albums []*domain.TrackAlbum, ordered bool) error {
	// Collect old album IDs before DELETE so their stats are recalculated too
	allIDs := make(map[string]struct{})
	rows, err := tx.QueryContext(ctx, `SELECT album_id FROM track_albums WHERE track_id = $1`, trackID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		allIDs[id] = struct{}{}
	}
	rows.Close()

	if err := rows.Err(); err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM track_albums WHERE track_id = $1`, trackID)
	if err != nil {
		return err
	}

	query := `INSERT INTO track_albums (track_id, album_id, track_number, disc_number)
		 VALUES ($1,$2,$3,$4)`
	if ordered {
		query = `INSERT INTO track_albums (track_id, album_id, track_number, disc_number, sort_order)
		 VALUES ($1,$2,$3,$4,$5)`
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i, tal := range albums {
		allIDs[tal.AlbumID] = struct{}{}
		args := []any{trackID, tal.AlbumID, tal.TrackNumber, tal.DiscNumber}
		if ordered {
			args = append(args, i)
		}
		_, err = stmt.ExecContext(ctx, args...)
		if err != nil {
			return err
		}
	}

	// Update song_count and duration for all affected albums (old + new)
	if len(allIDs) > 0 {
		ids := make([]string, 0, len(allIDs))
		for id := range allIDs {
			ids = append(ids, id)
		}
		if err := updateAlbumStats(ctx, tx, ids); err != nil {
			return err
		}
	}

	return nil
}

// FindVersionsByExternalID returns the sibling versions sharing the given
// (metadataSource, externalID) identity. The source is required: different
// sources can legally reuse the same external_id, so a bare external_id
// lookup would pull in unrelated groups. Membership is derived from the
// tracks table's current (metadata_source, external_id) rather than the
// track_version_groups mirror, so a scan that has just aligned a member to a
// new group key is visible immediately (no two-table sync window).
func (r *TrackRepo) FindVersionsByExternalID(ctx context.Context, metadataSource, externalID string, excludeTrackID string, accessibleLibIDs []string) ([]domain.Track, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT t.id, t.library_id, t.title,
		 t.cover_image_id,
		 t.duration, t.bit_rate, t.sample_rate, t.channels,
		 t.file_path, t.file_size, t.file_format, t.audio_codec, t.external_id, t.metadata_source, t.external_ids, t.acoust_id, t.hash,
		 t.lyrics_mask, t.lyrics_offset, t.heat, t.play_count, t.last_played_at, t.metadata, t.version, t.version_label, t.created_at, t.updated_at, t.title_source
		 FROM tracks t
		 WHERE t.metadata_source = $1 AND t.external_id = $2 AND t.id != $3 AND t.library_id = ANY($4) AND t.version >= 1
		 ORDER BY t.version`, metadataSource, externalID, excludeTrackID, pq.Array(accessibleLibIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tracks []domain.Track
	for rows.Next() {
		t, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, *t)
	}
	return tracks, rows.Err()
}

// VersionGroupKey identifies a version group by its (metadata_source,
// external_id) identity. Two sources can legitimately use the same
// external_id for different works, so the key must carry the source — a bare
// external_id key would silently merge unrelated groups.
type VersionGroupKey struct {
	MetadataSource string
	ExternalID     string
}

// FindVersionsByExternalIDBulk loads every track whose current identity
// matches one of the requested (metadata_source, external_id) pairs, grouped
// by that same pair. Group membership is derived from the tracks table
// directly (not the track_version_groups mirror), so a scan that has just
// aligned a member to a new group key is visible immediately. Only grouped
// tracks (version >= 1) participate; version-0 singletons are excluded so a
// lone track sharing an id in another library never shows up as a "version".
func (r *TrackRepo) FindVersionsByExternalIDBulk(ctx context.Context, keys []VersionGroupKey, accessibleLibIDs []string) (map[VersionGroupKey][]domain.Track, error) {
	return findVersionsByExternalIDBulk(ctx, r.db, keys, accessibleLibIDs)
}

func findVersionsByExternalIDBulk(ctx context.Context, db trackQueryer, keys []VersionGroupKey, accessibleLibIDs []string) (map[VersionGroupKey][]domain.Track, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	// Two parallel arrays feed the row-constructor match below; the source
	// dimension is pushed down so rows carrying the same external_id under a
	// different source are not shipped back just to be discarded in memory.
	sources := make([]string, len(keys))
	extIDs := make([]string, len(keys))
	for i, k := range keys {
		sources[i] = k.MetadataSource
		extIDs[i] = k.ExternalID
	}
	rows, err := db.QueryContext(ctx,
		`SELECT t.external_id, t.id, t.library_id, t.title,
		 t.cover_image_id,
		 t.duration, t.bit_rate, t.sample_rate, t.channels,
		 t.file_path, t.file_size, t.file_format, t.audio_codec, t.external_id, t.metadata_source, t.external_ids, t.acoust_id, t.hash,
		 t.lyrics_mask, t.lyrics_offset, t.heat, t.play_count, t.last_played_at, t.metadata, t.version, t.version_label, t.created_at, t.updated_at, t.title_source
		 FROM tracks t
		 WHERE EXISTS (
		   SELECT 1 FROM unnest($1::text[], $2::text[]) AS u(source, ext_id)
		   WHERE u.source = t.metadata_source AND u.ext_id = t.external_id
		 )
		 AND t.library_id = ANY($3) AND t.version >= 1
		 ORDER BY t.metadata_source, t.external_id, t.version`, pq.Array(sources), pq.Array(extIDs), pq.Array(accessibleLibIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[VersionGroupKey][]domain.Track)
	for rows.Next() {
		var groupExtID string
		t, err := scanTrackWithExtID(rows, &groupExtID)
		if err != nil {
			return nil, err
		}
		key := VersionGroupKey{MetadataSource: t.MetadataSource, ExternalID: groupExtID}
		result[key] = append(result[key], *t)
	}
	return result, rows.Err()
}

// scanTrackWithExtID scans a track row whose first column is a version-group
// external id, then the canonical track columns — all in a single Scan so the
// row is consumed exactly once.
func scanTrackWithExtID(scanner interface {
	Scan(dest ...interface{}) error
}, groupExtID *string) (*domain.Track, error) {
	var t domain.Track
	var metadata sql.NullString
	var coverID sql.NullString
	var extIDs []byte
	dests := trackScanDests(&t, &metadata, &coverID, &extIDs)
	all := make([]interface{}, 0, len(dests)+1)
	all = append(all, groupExtID)
	all = append(all, dests...)
	if err := scanner.Scan(all...); err != nil {
		return nil, err
	}
	if err := finishTrackScan(&t, metadata, coverID, extIDs); err != nil {
		return nil, err
	}
	return &t, nil
}

// MergeTrack is a lightweight track projection for the duplicate-merge pass.
type MergeTrack struct {
	ID              string
	Title           string
	Artists         string // \x1f-separated, ordered (unit separator cannot appear in names)
	Albums          string // \x1f-separated, ordered (unit separator cannot appear in titles)
	MetadataSource  string
	ExternalID      string
	ExternalIDs     map[string]string
	Version         int
	ConfirmedUserID bool // primary user identity confirmed by the library owner for this file hash
}

// FindByExternalID finds an eligible alignment target by primary ID or alias,
// preferring version 1. Targets need a primary ID, and a platform identity
// never aligns to the default source just because an alias matches.
func (r *TrackRepo) FindByExternalID(ctx context.Context, libraryID, source, externalID, excludeID string) (*domain.Track, error) {
	extJSON, err := externalIDsJSON(map[string]string{source: externalID})
	if err != nil {
		return nil, err
	}
	row := r.db.QueryRowContext(ctx,
		`SELECT id, library_id, title,
		 cover_image_id,
		 duration, bit_rate, sample_rate, channels,
		 file_path, file_size, file_format, audio_codec, external_id, metadata_source, external_ids, acoust_id, hash,
		 lyrics_mask, lyrics_offset, heat, play_count, last_played_at, metadata, version, version_label, created_at, updated_at, title_source
		 FROM tracks
		 WHERE library_id = $1 AND id != $4 AND external_id <> ''
		   AND (metadata_source <> $6 OR $2 = $6) AND (
		   (metadata_source = $2 AND external_id = $3) OR
		   external_ids @> $5::jsonb
		 )
		 ORDER BY (version = 1) DESC, version ASC, created_at ASC
		 LIMIT 1`,
		libraryID, source, externalID, excludeID, extJSON, utils.DefaultSource)
	t, err := scanTrack(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return t, nil
}

// externalIDsJSON renders a source→id map as a JSON object literal for the
// jsonb containment operator, escaping values through the shared marshaler.
// A marshal failure is returned (never a "{}" fallback — a silent "{}" would
// make `external_ids @> '{}'` match nearly every row).
func externalIDsJSON(m map[string]string) (string, error) {
	b, err := marshalExternalIDs(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// externalIDsArg renders a track source→id map for the jsonb column using
// the shared marshaler. A marshal failure is returned rather than silently
// writing the empty object (which would drop the merge data).
func externalIDsArg(m map[string]string) ([]byte, error) {
	b, err := marshalExternalIDs(m)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// VersionGroupMember projects a track that belongs to a version group for
// the group-sync pass: the group key as recorded in track_version_groups plus
// the track's current identity. Loaded in a single query so the sync does not
// issue a version lookup and a full FindByID per member.
type VersionGroupMember struct {
	TrackID     string
	Version     int
	GroupSource string
	GroupExtID  string
	Source      string
	ExternalID  string
	ExternalIDs map[string]string
}

// LoadVersionGroupMembers loads every track referenced by track_version_groups
// together with the group key and the track's current identity.
func (r *TrackRepo) LoadVersionGroupMembers(ctx context.Context, libraryID string) ([]VersionGroupMember, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT g.track_id, t.version, g.metadata_source, g.external_id, t.metadata_source, t.external_id, t.external_ids
		 FROM track_version_groups g
		 JOIN tracks t ON t.id = g.track_id
		 WHERE g.library_id = $1`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []VersionGroupMember
	for rows.Next() {
		var m VersionGroupMember
		var extIDs []byte
		if err := rows.Scan(&m.TrackID, &m.Version, &m.GroupSource, &m.GroupExtID, &m.Source, &m.ExternalID, &extIDs); err != nil {
			return nil, err
		}
		if err := parseExternalIDs(extIDs, &m.ExternalIDs); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LoadMergeCandidates loads every track of the library together with its
// ordered artists and albums, for the duplicate-merge pass. The artists and
// albums aggregates are computed in two grouped CTE passes (one index scan
// per association table) instead of a correlated subquery per track.
//
// Artists are \x1f-separated; albums use the same unit separator, which
// cannot appear in names or titles, so mergeKey can split on it unambiguously
// (a comma separator would break names like "Earth, Wind & Fire").
func (r *TrackRepo) LoadMergeCandidates(ctx context.Context, libraryID string) ([]MergeTrack, error) {
	rows, err := r.db.QueryContext(ctx,
		`WITH arts AS (
		    SELECT ta.track_id, string_agg(a.name, E'\x1f' ORDER BY ta.sort_order, a.name) AS artists
		    FROM track_artists ta JOIN artists a ON a.id = ta.artist_id
		    GROUP BY ta.track_id
		 ), albs AS (
		    SELECT tal.track_id, string_agg(al.title, E'\x1f' ORDER BY tal.disc_number, tal.track_number) AS albums
		    FROM track_albums tal JOIN albums al ON al.id = tal.album_id
		    GROUP BY tal.track_id
		 )
		 SELECT t.id, t.title, t.metadata_source, t.external_id, t.external_ids, t.version,
		        COALESCE(arts.artists, '') AS artists,
		        COALESCE(albs.albums, '') AS albums,
		        t.metadata_source = 'user' AND t.external_id <> '' AND t.hash <> '' AND EXISTS (
		            SELECT 1 FROM user_metadata u
		            WHERE u.user_id = l.owner_id AND u.file_hash = t.hash
		              AND u.metadata_source = t.metadata_source AND u.external_id = t.external_id
		        ) AS confirmed_user_id
		 FROM tracks t
		 JOIN libraries l ON l.id = t.library_id
		 LEFT JOIN arts ON arts.track_id = t.id
		 LEFT JOIN albs ON albs.track_id = t.id
		 WHERE t.library_id = $1`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MergeTrack
	for rows.Next() {
		var mt MergeTrack
		var extIDs []byte
		if err := rows.Scan(&mt.ID, &mt.Title, &mt.MetadataSource, &mt.ExternalID, &extIDs, &mt.Version, &mt.Artists, &mt.Albums, &mt.ConfirmedUserID); err != nil {
			return nil, err
		}
		if err := parseExternalIDs(extIDs, &mt.ExternalIDs); err != nil {
			return nil, err
		}
		out = append(out, mt)
	}
	return out, rows.Err()
}

// TrackIDsInVersionGroups returns the set of track ids that already belong
// to a version group (produced by a previous resolveVersions pass).
func (r *TrackRepo) TrackIDsInVersionGroups(ctx context.Context, libraryID string) (map[string]bool, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT track_id FROM track_version_groups WHERE library_id = $1`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	set := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		set[id] = true
	}
	return set, rows.Err()
}

// UpdateMergeFields aligns the identity of an unconfirmed track and adds
// aliases. The group wins alias conflicts, then the final primary identity
// (including any user correction) wins its own source key.
func (r *TrackRepo) UpdateMergeFields(ctx context.Context, id, metadataSource, externalID string, externalIDs map[string]string) error {
	ext, err := externalIDsArg(externalIDs)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`WITH identity AS (
			SELECT t.id, COALESCE(u.metadata_source, $1) AS source,
			       COALESCE(u.external_id, $2) AS external_id
			FROM tracks t JOIN libraries l ON l.id = t.library_id
			LEFT JOIN user_metadata u ON u.user_id = l.owner_id AND u.file_hash = t.hash
				AND t.hash <> '' AND u.external_id <> ''
			WHERE t.id = $4
		)
		UPDATE tracks t SET metadata_source = i.source, external_id = i.external_id,
			external_ids = CASE WHEN t.external_id <> '' THEN jsonb_build_object(t.metadata_source, t.external_id) ELSE '{}'::jsonb END ||
				t.external_ids ||
				$3::jsonb ||
				CASE WHEN i.external_id <> '' THEN jsonb_build_object(i.source, i.external_id) ELSE '{}'::jsonb END,
			updated_at = NOW()
		FROM identity i WHERE t.id = i.id`,
		sourceOrDefault(metadataSource), externalID, ext, id)
	return err
}

// AddExternalID adds a single (source, external id) alias into a track's
// external_ids without touching its primary source/id. The alias is only
// written when that source key is absent (insert-only): an existing alias is
// never overwritten. Used to backfill a platform id discovered during
// artist-avatar disambiguation so the track is keyed under the new source on
// future scans.
func (r *TrackRepo) AddExternalID(ctx context.Context, trackID, source, id string) error {
	if trackID == "" || source == "" || id == "" {
		return nil
	}
	src := sourceOrDefault(source)
	ext, err := marshalExternalIDs(map[string]string{src: id})
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`UPDATE tracks SET external_ids = COALESCE(external_ids, '{}'::jsonb) || $2::jsonb, updated_at = NOW()
		 WHERE id = $1 AND NOT (COALESCE(external_ids, '{}'::jsonb) ? $3)`,
		trackID, ext, src)
	return err
}

// updateAlbumStats refreshes song_count and duration for the given albums.
// Only main-version tracks (version = 0 or 1) are counted so secondary
// versions (version > 1) do not inflate the song count or total duration.
func updateAlbumStats(ctx context.Context, tx *sql.Tx, albumIDs []string) error {
	if len(albumIDs) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE albums al
		SET song_count = (SELECT COUNT(*)
		                  FROM track_albums ta
		                  JOIN tracks t ON t.id = ta.track_id
		                  WHERE ta.album_id = al.id AND t.version <= 1),
		    duration   = (SELECT COALESCE(SUM(t.duration), 0)
		                  FROM track_albums ta
		                  JOIN tracks t ON t.id = ta.track_id
		                  WHERE ta.album_id = al.id AND t.version <= 1),
		    updated_at = NOW()
		WHERE al.id = ANY($1)`, pq.Array(albumIDs))
	return err
}

// UpdateAlbumStats refreshes song_count and duration for the given albums.
// It creates its own transaction.
func (r *TrackRepo) UpdateAlbumStats(ctx context.Context, albumIDs []string) error {
	if len(albumIDs) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := updateAlbumStats(ctx, tx, albumIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// RefreshAlbumsAfterRegroup refreshes the saved track's old and current albums
// and the albums of every track in either affected version group.
func (r *TrackRepo) RefreshAlbumsAfterRegroup(ctx context.Context, track, previous *domain.Track) error {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT ta.album_id
		FROM track_albums ta JOIN tracks t ON t.id = ta.track_id
		WHERE t.library_id = $1 AND (t.id = $2
		 OR ($4 <> '' AND t.metadata_source = $3 AND t.external_id = $4)
		 OR ($6 <> '' AND t.metadata_source = $5 AND t.external_id = $6))`,
		track.LibraryID, track.ID, sourceOrDefault(previous.MetadataSource), previous.ExternalID,
		sourceOrDefault(track.MetadataSource), track.ExternalID)
	if err != nil {
		return err
	}
	defer rows.Close()
	ids := make([]string, 0, len(previous.Albums))
	for _, link := range previous.Albums {
		ids = append(ids, link.AlbumID)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := LockAlbumsForUpdate(ctx, tx, ids); err != nil {
		return err
	}
	if err := updateAlbumStats(ctx, tx, ids); err != nil {
		return err
	}
	return tx.Commit()
}

// AlbumIDsByLibrary returns distinct album IDs for all tracks in the given library.
func (r *TrackRepo) AlbumIDsByLibrary(ctx context.Context, libraryID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT ta.album_id
		FROM track_albums ta
		JOIN tracks t ON t.id = ta.track_id
		WHERE t.library_id = $1`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
