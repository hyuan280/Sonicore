package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
)

func TestFindByExternalIDFiltersBeforeChoosingMainVersion(t *testing.T) {
	db, mock := newMockDB(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta(`WHERE library_id = $1 AND id != $4 AND external_id <> ''
		   AND (metadata_source <> $6 OR $2 = $6) AND (
		   (metadata_source = $2 AND external_id = $3) OR
		   external_ids @> $5::jsonb
		 )
		 ORDER BY (version = 1) DESC, version ASC, created_at ASC
		 LIMIT 1`)).
		WithArgs("lib", "musicbrainz", "mbid", "new-track", `{"musicbrainz":"mbid"}`, "user").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "library_id", "title", "cover_image_id", "duration", "bit_rate", "sample_rate", "channels",
			"file_path", "file_size", "file_format", "audio_codec", "external_id", "metadata_source", "external_ids", "acoust_id",
			"hash", "lyrics_mask", "lyrics_offset", "heat", "play_count", "last_played_at", "metadata", "version", "version_label",
			"created_at", "updated_at", "title_source",
		}).AddRow("netease-track", "lib", "Song", nil, 180, 320, 44100, 2,
			"song.mp3", 1000, "mp3", "mp3", "123", "netease", `{"musicbrainz":"mbid"}`, "",
			"hash", 0, 0, 0, 0, nil, nil, 2, "", now, now, "embedded"))

	track, err := NewTrackRepo(db).FindByExternalID(t.Context(), "lib", "musicbrainz", "mbid", "new-track")
	require.NoError(t, err)
	require.NotNil(t, track)
	assert.Equal(t, "netease-track", track.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateFromScanChecksPreviousTitle(t *testing.T) {
	for _, count := range []int64{0, 1} {
		db, mock := newMockDB(t)
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta(`title=$20, title_source=$21 WHERE id=$18 AND title=$22 AND title_source=$23 AND hash=$24`)).
			WillReturnResult(sqlmock.NewResult(0, count))
		previous := &domain.Track{ID: "t-001", Hash: "hash-1", Title: "Artist - Song", TitleSource: domain.TitleSourceEmbedded}
		track := *previous
		track.Title = "Song"
		if count == 0 {
			mock.ExpectRollback()
			require.Error(t, NewTrackRepo(db).UpdateFromScan(t.Context(), &track, previous))
		} else {
			mock.ExpectCommit()
			require.NoError(t, NewTrackRepo(db).UpdateFromScan(t.Context(), &track, previous))
		}
		require.NoError(t, mock.ExpectationsWereMet())
	}
}

func TestUpdateFromScanLeavesUnchangedTitleOutOfSQL(t *testing.T) {
	db, mock := newMockDB(t)
	previous := &domain.Track{ID: "t-001", Title: "Original", TitleSource: domain.TitleSourceEmbedded}
	track := *previous
	track.Duration = 180
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`version_label=$17, updated_at=NOW() WHERE id=$18`)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, NewTrackRepo(db).UpdateFromScan(t.Context(), &track, previous))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateFromScanSkipsStaleAlbumLinks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		expected []*domain.TrackAlbum
		actualID string
	}{
		{name: "album added after scan read", actualID: "user-album"},
		{name: "placeholder replaced after scan read", expected: []*domain.TrackAlbum{{AlbumID: "unknown", DiscNumber: 1}}, actualID: "user-album"},
		{name: "placeholder renamed in place", expected: []*domain.TrackAlbum{{AlbumID: "unknown", DiscNumber: 1, Album: &domain.Album{Title: domain.UnknownAlbumName}}}, actualID: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMockDB(t)
			previous := &domain.Track{ID: "track", Hash: "same", Albums: tc.expected}
			track := *previous
			track.Albums = []*domain.TrackAlbum{{AlbumID: "scan-album"}}
			mock.ExpectBegin()
			mock.ExpectQuery(`SELECT id FROM albums .* FOR NO KEY UPDATE`).
				WillReturnRows(sqlmock.NewRows([]string{"id"}))
			mock.ExpectExec(`UPDATE tracks SET`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`SELECT ta.album_id, ta.track_number, ta.disc_number, al.title`).WithArgs(track.ID).
				WillReturnRows(sqlmock.NewRows([]string{"album_id", "track_number", "disc_number", "title"}).AddRow(tc.actualID, 0, 1, "User Album"))
			mock.ExpectCommit()
			require.NoError(t, NewTrackRepo(db).UpdateFromScan(t.Context(), &track, previous))
			require.Empty(t, track.Albums, "do not enrich the rejected association")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUpdateFromScanRebuildsLinksForReplacedFile(t *testing.T) {
	for _, tc := range []struct {
		name     string
		albumErr error
	}{
		{name: "commits both links"},
		{name: "rolls back on album failure", albumErr: sqlmock.ErrCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMockDB(t)
			previous := &domain.Track{ID: "track", Hash: "old-hash", Title: "Song", VersionLabel: "Live · FLAC"}
			track := *previous
			track.Hash = "new-hash"
			track.Artists = []*domain.TrackArtist{{ArtistID: "new-artist", Role: "performer"}}
			track.Albums = []*domain.TrackAlbum{{AlbumID: "new-album", TrackNumber: 5, DiscNumber: 2}}

			mock.ExpectBegin()
			mock.ExpectExec(regexp.QuoteMeta(`WHERE id=$18 AND hash=$20`)).
				WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_artists WHERE track_id = $1`)).
				WithArgs(track.ID).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectPrepare(`INSERT INTO track_artists`).ExpectExec().
				WithArgs(track.ID, "new-artist", "performer", 0).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(regexp.QuoteMeta(`SELECT album_id FROM track_albums WHERE track_id = $1`)).
				WithArgs(track.ID).WillReturnRows(sqlmock.NewRows([]string{"album_id"}).AddRow("old-album"))
			mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_albums WHERE track_id = $1`)).
				WithArgs(track.ID).WillReturnResult(sqlmock.NewResult(0, 1))
			insert := mock.ExpectPrepare(`INSERT INTO track_albums`).ExpectExec().WithArgs(track.ID, "new-album", 5, 2)
			if tc.albumErr != nil {
				insert.WillReturnError(tc.albumErr)
				mock.ExpectRollback()
			} else {
				insert.WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectExec(`UPDATE albums al`).WillReturnResult(sqlmock.NewResult(0, 2))
				mock.ExpectCommit()
			}

			err := NewTrackRepo(db).UpdateFromScan(t.Context(), &track, previous)
			if tc.albumErr != nil {
				require.ErrorIs(t, err, tc.albumErr)
				require.Equal(t, previous.VersionLabel, track.VersionLabel)
			} else {
				require.NoError(t, err)
				require.Empty(t, track.VersionLabel, "a new file must not inherit the old label even when the identity is unchanged")
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUpdateFromScanDetachesReplacedRecording(t *testing.T) {
	db, mock := newMockDB(t)
	previous := &domain.Track{ID: "track", Hash: "old-hash", MetadataSource: "musicbrainz", ExternalID: "old", Version: 2, VersionLabel: "old label"}
	track := *previous
	track.Hash, track.ExternalID = "new-hash", "new"
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`WHERE id=$18 AND hash=$20`)).
		WithArgs(track.Duration, track.BitRate, track.SampleRate, track.Channels, track.FilePath, track.FileSize, track.FileFormat, track.AudioCodec,
			"new", "musicbrainz", sqlmock.AnyArg(), track.AcoustID, "new-hash", track.LyricsMask, track.Metadata, 0, "", track.ID, sqlmock.AnyArg(), "old-hash").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_version_groups WHERE track_id = $1`)).WithArgs(track.ID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM track_artists`).WithArgs(track.ID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectPrepare(`INSERT INTO track_artists`)
	mock.ExpectQuery(`SELECT album_id FROM track_albums`).WithArgs(track.ID).WillReturnRows(sqlmock.NewRows([]string{"album_id"}))
	mock.ExpectExec(`DELETE FROM track_albums`).WithArgs(track.ID).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectPrepare(`INSERT INTO track_albums`)
	mock.ExpectCommit()
	require.NoError(t, NewTrackRepo(db).UpdateFromScan(t.Context(), &track, previous))
	require.Zero(t, track.Version)
	require.Empty(t, track.VersionLabel)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateFromScanDetachesWhenExternalSourceChanges(t *testing.T) {
	db, mock := newMockDB(t)
	previous := &domain.Track{ID: "track", Hash: "same-file", MetadataSource: "user", ExternalID: "123", Version: 2, VersionLabel: "Live"}
	track := *previous
	track.MetadataSource = "netease"
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`WHERE id=$18`)).
		WithArgs(track.Duration, track.BitRate, track.SampleRate, track.Channels, track.FilePath, track.FileSize, track.FileFormat, track.AudioCodec,
			"123", "netease", sqlmock.AnyArg(), track.AcoustID, track.Hash, track.LyricsMask, track.Metadata, 0, "Live", track.ID, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_version_groups WHERE track_id = $1`)).WithArgs(track.ID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, NewTrackRepo(db).UpdateFromScan(t.Context(), &track, previous))
	require.Zero(t, track.Version)
	require.Equal(t, "Live", track.VersionLabel)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCommitReidentificationRollsBackOnCacheError(t *testing.T) {
	db, mock := newMockDB(t)
	previous := &domain.Track{ID: "t-001", Hash: "hash-1", Title: "Confirmed", TitleSource: domain.TitleSourceUser}
	track := *previous
	track.Title, track.TitleSource = "Local", domain.TitleSourceEmbedded
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`title=$20, title_source=$21 WHERE id=$18 AND title=$22 AND title_source=$23 AND hash=$24`)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_artists WHERE track_id = $1`)).WithArgs(track.ID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO track_artists`))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM user_metadata WHERE user_id=$1 AND file_hash=$2`)).
		WithArgs("owner", track.Hash).WillReturnError(sqlmock.ErrCancelled)
	mock.ExpectRollback()
	require.ErrorIs(t, NewTrackRepo(db).CommitReidentification(t.Context(), &track, previous, []*domain.TrackArtist{}, nil, "owner"), sqlmock.ErrCancelled)
	require.NoError(t, mock.ExpectationsWereMet())
}

func testTrack() *domain.Track {
	now := time.Date(2024, 10, 1, 20, 0, 0, 0, time.UTC)
	return &domain.Track{
		ID:             "t-001",
		LibraryID:      "lib-001",
		Title:          "Song",
		Duration:       240,
		BitRate:        320,
		SampleRate:     44100,
		Channels:       2,
		FilePath:       "/music/song.mp3",
		FileSize:       10_000_000,
		FileFormat:     "mp3",
		AudioCodec:     "mp3",
		ExternalID:     "mbid-1",
		MetadataSource: "musicbrainz",
		Hash:           "hash-1",
		LyricsMask:     0,
		LyricsOffset:   0,
		Heat:           1,
		PlayCount:      0,
		Version:        1,
		VersionLabel:   "",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
}

func trackColumns() []string {
	return []string{"id", "library_id", "title", "cover_image_id",
		"duration", "bit_rate", "sample_rate", "channels",
		"file_path", "file_size", "file_format", "audio_codec", "external_id", "metadata_source", "external_ids", "acoust_id", "hash",
		"lyrics_mask", "lyrics_offset", "heat", "play_count", "last_played_at", "metadata", "version", "version_label", "created_at", "updated_at", "title_source"}
}

func trackValues(t *domain.Track) []driver.Value {
	extIDs := "{}"
	if len(t.ExternalIDs) > 0 {
		b, _ := json.Marshal(t.ExternalIDs)
		extIDs = string(b)
	}
	vals := []driver.Value{
		t.ID, t.LibraryID, t.Title, t.CoverImageID,
		t.Duration, t.BitRate, t.SampleRate, t.Channels,
		t.FilePath, t.FileSize, t.FileFormat, t.AudioCodec, t.ExternalID, "musicbrainz", extIDs, t.AcoustID, t.Hash,
		t.LyricsMask, t.LyricsOffset, t.Heat, t.PlayCount, t.LastPlayedAt, t.Metadata, t.Version, t.VersionLabel, t.CreatedAt, t.UpdatedAt, string(t.TitleSource),
	}
	return vals
}

func trackRows(t *domain.Track) *sqlmock.Rows {
	return sqlmock.NewRows(trackColumns()).AddRow(trackValues(t)...)
}

func TestTrackRepoFindByHash(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()

	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE hash = $1`)).
		WithArgs("hash-1").
		WillReturnRows(trackRows(track))

	got, err := repo.FindByHash(context.Background(), "hash-1")
	require.NoError(t, err)
	assert.Equal(t, track.ID, got.ID)
	assert.Equal(t, track.Title, got.Title)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoFindByLibraryID(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	t1, t2 := testTrack(), testTrack()
	t2.ID = "t-002"

	rows := sqlmock.NewRows(trackColumns()).
		AddRow(trackValues(t1)...).
		AddRow(trackValues(t2)...)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE library_id = ANY($1)`)).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(rows)

	got, err := repo.FindByLibraryID(context.Background(), "lib-001")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, t1.ID, got[0].ID)
}

func TestTrackRepoFindByLibraryIDEmpty(t *testing.T) {
	db, _ := newMockDB(t)
	repo := NewTrackRepo(db)

	got, err := repo.FindByLibraryID(context.Background())
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestTrackRepoFindByIDWithRelations(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()

	// main query
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).
		WithArgs("t-001").
		WillReturnRows(trackRows(track))

	// LoadTrackAlbums
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_albums ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "album_id", "track_number", "disc_number", "title", "cover_image_id", "year", "genre"}).
			AddRow("t-001", "alb-1", 1, 1, "Album", nil, 0, ""))

	// LoadTrackArtists
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}).
			AddRow("t-001", "a-1", "main", 0, "Artist", "", "musicbrainz"))

	got, err := repo.FindByID(context.Background(), "t-001")
	require.NoError(t, err)
	assert.Equal(t, track.ID, got.ID)
	require.Len(t, got.Albums, 1)
	assert.Equal(t, "Album", got.Albums[0].Album.Title)
	require.Len(t, got.Artists, 1)
	assert.Equal(t, "Artist", got.Artists[0].Artist.Name)
	assert.Equal(t, got.Artists[0].Artist, got.Artist)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoFindByIDNotfound(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).
		WithArgs("missing").
		WillReturnError(sql.ErrNoRows)

	_, err := repo.FindByID(context.Background(), "missing")
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestTrackRepoFindByIDsEmpty(t *testing.T) {
	db, _ := newMockDB(t)
	repo := NewTrackRepo(db)

	got, err := repo.FindByIDs(context.Background(), nil)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestTrackRepoFindByIDs(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	t1, t2 := testTrack(), testTrack()
	t2.ID = "t-002"

	rows := sqlmock.NewRows(trackColumns()).
		AddRow(trackValues(t1)...).
		AddRow(trackValues(t2)...)
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = ANY($1)`)).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(rows)

	// Bulk albums: only t-001 has one
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_albums ta`)).
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "album_id", "track_number", "disc_number", "title", "cover_image_id", "year", "genre"}).
			AddRow("t-001", "alb-1", 1, 1, "Album", nil, 0, ""))

	// Bulk artists: t-002 has one
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}).
			AddRow("t-002", "a-2", "main", 0, "Artist2", "", "musicbrainz"))

	got, err := repo.FindByIDs(context.Background(), []string{"t-001", "t-002"})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Len(t, got[0].Albums, 1)
	require.Len(t, got[1].Artists, 1)
	assert.Equal(t, "Artist2", got[1].Artist.Name)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoFindByArtistID(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()

	mock.ExpectQuery(regexp.QuoteMeta(`WHERE ta.artist_id = $1`)).
		WithArgs("a-1").
		WillReturnRows(sqlmock.NewRows(trackColumns()).AddRow(trackValues(track)...))

	// bulk loads after rows
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_albums ta`)).
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "album_id", "track_number", "disc_number", "title", "cover_image_id", "year", "genre"}))

	got, err := repo.FindByArtistID(context.Background(), "a-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
}

func TestTrackRepoFindAccessibleArtistTracksPastFirstHundred(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()
	track.Version = 2
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(DISTINCT r.id),`)).
		WithArgs("u-1", "a-1").
		WillReturnRows(sqlmock.NewRows([]string{"count", "roles"}).AddRow(101, "{composer}"))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM artist_tracks r JOIN tracks t ON t.id = r.id
		 ORDER BY t.heat DESC, t.title, t.id LIMIT $3 OFFSET $4`)).
		WithArgs("u-1", "a-1", 20, 100).
		WillReturnRows(sqlmock.NewRows(trackColumns()).AddRow(trackValues(track)...))

	mock.ExpectCommit()
	tracks, total, roles, err := repo.FindAccessibleArtistTracks(context.Background(), "a-1", "u-1", 6, 20, "heat")
	require.NoError(t, err)
	require.Len(t, tracks, 1)
	assert.Equal(t, track.ID, tracks[0].ID)
	assert.Equal(t, 101, total)
	assert.Equal(t, []string{"composer"}, roles)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoFindAccessibleArtistTracksPastLastPage(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(DISTINCT r.id),`)).
		WithArgs("u-1", "a-1").
		WillReturnRows(sqlmock.NewRows([]string{"count", "roles"}).AddRow(20, "{performer}"))
	mock.ExpectCommit()

	tracks, total, roles, err := repo.FindAccessibleArtistTracks(context.Background(), "a-1", "u-1", 2, 20, "")
	require.NoError(t, err)
	assert.Empty(t, tracks)
	assert.Equal(t, 20, total)
	assert.Equal(t, []string{"performer"}, roles)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoFindByAlbumID(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()

	mock.ExpectQuery(regexp.QuoteMeta(`WHERE ta.album_id = $1`)).
		WithArgs("alb-1").
		WillReturnRows(sqlmock.NewRows(trackColumns()).AddRow(trackValues(track)...))

	got, err := repo.FindByAlbumID(context.Background(), "alb-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, track.ID, got[0].ID)
}

func TestTrackRepoUpdateLyricsOffset(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)

	mock.ExpectExec(regexp.QuoteMeta(`UPDATE tracks SET lyrics_offset=$1, updated_at=NOW() WHERE id=$2`)).
		WithArgs(1.5, "t-001").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, repo.UpdateLyricsOffset(context.Background(), "t-001", 1.5))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoDeleteByFilePath(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)

	mock.ExpectQuery(regexp.QuoteMeta(`DELETE FROM tracks WHERE file_path = $1 AND library_id = $2 RETURNING id`)).
		WithArgs("/music/song.mp3", "lib-001").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("t-001"))

	id, err := repo.DeleteByFilePath(context.Background(), "/music/song.mp3", "lib-001")
	require.NoError(t, err)
	assert.Equal(t, "t-001", id)
}

func TestTrackRepoDeleteByFilePathNoRows(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)

	mock.ExpectQuery(regexp.QuoteMeta(`DELETE FROM tracks WHERE file_path = $1 AND library_id = $2 RETURNING id`)).
		WithArgs("/gone.mp3", "lib-001").
		WillReturnError(sql.ErrNoRows)

	id, err := repo.DeleteByFilePath(context.Background(), "/gone.mp3", "lib-001")
	require.NoError(t, err)
	assert.Equal(t, "", id)
}

func TestTrackRepoReplaceTrackArtists(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	artists := []*domain.TrackArtist{
		{TrackID: "t-001", ArtistID: "a-1", Role: "main"},
		{TrackID: "t-001", ArtistID: "a-2", Role: "feat", SortOrder: 5},
	}

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_artists WHERE track_id = $1`)).
		WithArgs("t-001").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO track_artists (track_id, artist_id, role, sort_order)`))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO track_artists`)).
		WithArgs("t-001", "a-1", "main", 0). // SortOrder 0 falls back to index 0
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO track_artists`)).
		WithArgs("t-001", "a-2", "feat", 5).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	require.NoError(t, repo.ReplaceTrackArtists(context.Background(), "t-001", artists))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoReplaceTrackArtistsRollback(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_artists WHERE track_id = $1`)).
		WillReturnError(sqlmock.ErrCancelled)
	mock.ExpectRollback()

	err := repo.ReplaceTrackArtists(context.Background(), "t-001", nil)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoReplaceTrackAlbums(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	albums := []*domain.TrackAlbum{
		{TrackID: "t-001", AlbumID: "alb-1", TrackNumber: 1, DiscNumber: 1},
	}

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT album_id FROM track_albums WHERE track_id = $1`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"album_id"}).AddRow("alb-1"))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_albums WHERE track_id = $1`)).
		WithArgs("t-001").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO track_albums (track_id, album_id, track_number, disc_number)`))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO track_albums`)).
		WithArgs("t-001", "alb-1", 1, 1).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE albums al`)).
		WithArgs(sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	require.NoError(t, repo.ReplaceTrackAlbums(context.Background(), "t-001", albums))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoFindVersionsByExternalID(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()

	mock.ExpectQuery(regexp.QuoteMeta(`WHERE t.metadata_source = $1 AND t.external_id = $2 AND t.id != $3 AND t.library_id = ANY($4) AND t.version >= 1`)).
		WithArgs("musicbrainz", "mbid-1", "t-001", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows(trackColumns()).AddRow(trackValues(track)...))

	got, err := repo.FindVersionsByExternalID(context.Background(), "musicbrainz", "mbid-1", "t-001", []string{"lib-001"})
	require.NoError(t, err)
	require.Len(t, got, 1)
}

func TestTrackRepoFindVersionsByExternalIDBulk(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()

	cols := append([]string{"external_id"}, trackColumns()...)
	vals := append([]driver.Value{"mbid-1"}, trackValues(track)...)
	mock.ExpectQuery(`WHERE EXISTS\s*\(\s*SELECT 1 FROM unnest\(\$1::text\[\], \$2::text\[\]\) AS u\(source, ext_id\)\s*WHERE u\.source = t\.metadata_source AND u\.ext_id = t\.external_id\s*\)\s*AND t\.library_id = ANY\(\$3\) AND t\.version >= 1`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows(cols).AddRow(vals...))

	got, err := repo.FindVersionsByExternalIDBulk(context.Background(), []VersionGroupKey{{MetadataSource: "musicbrainz", ExternalID: "mbid-1"}}, []string{"lib-001"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	key := VersionGroupKey{MetadataSource: "musicbrainz", ExternalID: "mbid-1"}
	require.Len(t, got[key], 1)
}

func TestTrackRepoFindVersionsByExternalIDBulkEmpty(t *testing.T) {
	db, _ := newMockDB(t)
	repo := NewTrackRepo(db)

	got, err := repo.FindVersionsByExternalIDBulk(context.Background(), nil, nil)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestTrackRepoBatchCreate(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()
	track.Artists = []*domain.TrackArtist{{TrackID: "t-001", ArtistID: "a-1", Role: "main"}}
	track.Albums = []*domain.TrackAlbum{{TrackID: "t-001", AlbumID: "alb-1", TrackNumber: 1, DiscNumber: 1}}

	mock.ExpectBegin()
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO tracks`))
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO track_artists (track_id, artist_id, role, sort_order)`))
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO track_albums (track_id, album_id, track_number, disc_number)`))

	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO tracks`)).
		WithArgs(
			track.ID, track.LibraryID, track.Title, track.CoverImageID,
			track.Duration, track.BitRate, track.SampleRate, track.Channels,
			track.FilePath, track.FileSize, track.FileFormat, track.AudioCodec, track.ExternalID, "musicbrainz", []byte("{}"), track.AcoustID, track.Hash,
			track.LyricsMask, track.LyricsOffset, track.Heat, track.PlayCount, track.Metadata, track.Version, track.VersionLabel, track.CreatedAt, track.UpdatedAt, track.TitleSource).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO track_artists`)).
		WithArgs("t-001", "a-1", "main", 0).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO track_albums`)).
		WithArgs("t-001", "alb-1", 1, 1).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE albums al`)).
		WithArgs(sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	require.NoError(t, repo.BatchCreate(context.Background(), []domain.Track{*track}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTrackRepoBatchCreateRollback(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewTrackRepo(db)
	track := testTrack()

	mock.ExpectBegin()
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO tracks`))
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO track_artists (track_id, artist_id, role, sort_order)`))
	mock.ExpectPrepare(regexp.QuoteMeta(`INSERT INTO track_albums (track_id, album_id, track_number, disc_number)`))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO tracks`)).
		WillReturnError(sqlmock.ErrCancelled)
	mock.ExpectRollback()

	err := repo.BatchCreate(context.Background(), []domain.Track{*track})
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
