package scanner

import (
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/metadata"
	"github.com/sonicore/server/internal/infrastructure/repository"
)

func TestEnrichCommittedAlbumSkipsRemovedLink(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	e := &Engine{db: db, albumRepo: repository.NewAlbumRepo(db)}
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM albums .* FOR NO KEY UPDATE`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("old-album"))
	mock.ExpectQuery(`FROM track_albums WHERE track_id`).WithArgs("track", "old-album").
		WillReturnRows(sqlmock.NewRows([]string{"linked", "sole_album"}).AddRow(false, true))
	mock.ExpectRollback()

	require.NoError(t, e.enrichCommittedAlbum(t.Context(), "track", "old-album", &metadata.EnrichmentResult{Year: 2024, UserYear: true}, true, true))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAlbumEnrichmentChecksEditionBeforeWriting(t *testing.T) {
	album := &domain.Album{Title: "Album", MetadataSource: "netease", ExternalID: "old", Year: 2001, Genre: "Pop"}
	enrichment := &metadata.EnrichmentResult{Album: "Album", Source: "netease", AlbumExternalID: "other", Year: 2024}
	require.False(t, applyAlbumEnrichment(album, enrichment, true, true, true))
	require.Equal(t, "old", album.ExternalID)
	require.Equal(t, 2001, album.Year)

	enrichment.AlbumExternalID = "old"
	require.True(t, applyAlbumEnrichment(album, enrichment, false, true, true))
	require.Equal(t, 2024, album.Year)
}

func TestAlbumEnrichmentKeepsUserFieldsOnIDConflict(t *testing.T) {
	album := &domain.Album{Title: "Original", MetadataSource: "netease", ExternalID: "original", Year: 2001, Genre: "Pop"}
	enrichment := &metadata.EnrichmentResult{
		Album: "Original", Source: "netease", AlbumExternalID: "other", AlbumCountry: "CN",
		Year: 2003, Genre: "Rock", UserAlbum: true, UserYear: true, UserGenre: true,
	}
	require.True(t, applyAlbumEnrichment(album, enrichment, true, true, true))
	require.Equal(t, 2003, album.Year)
	require.Equal(t, "Rock", album.Genre)
	require.Equal(t, "original", album.ExternalID)
	require.Empty(t, album.Country)
}

func TestPrepareAlbumRejectsOtherRelease(t *testing.T) {
	for _, title := range []string{"Compilation", "Original"} {
		t.Run(title, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			e := &Engine{entities: metadata.NewEntityResolver(db)}
			cols := []string{"id", "title", "artist_id", "external_id", "metadata_source", "external_ids", "country", "year", "genre", "cover_image_id", "song_count", "duration", "created_at", "updated_at"}
			if title == "Original" {
				mock.ExpectQuery(`WHERE metadata_source = \$1 AND external_id = \$2`).WithArgs("netease", "other").
					WillReturnRows(sqlmock.NewRows(cols).AddRow("other-album", "Original", "other-artist", "other", "netease", "{}", "CN", 2020, "Pop", nil, 0, 0, time.Time{}, time.Time{}))
			}
			mock.ExpectQuery(`WHERE title_normalized = \$1 AND artist_id = \$2`).WithArgs("original", "artist").
				WillReturnRows(sqlmock.NewRows(cols).AddRow("original-album", "Original", "artist", "", "user", "{}", "", 0, "", nil, 0, 0, time.Time{}, time.Time{}))
			album, checked, err := e.prepareAlbum(t.Context(), "Original", "artist", 0, "", &metadata.EnrichmentResult{
				Album: title, Source: "netease", AlbumExternalID: "other", AlbumCountry: "CN", Year: 2003, UserYear: true,
			})
			require.NoError(t, err)
			require.Equal(t, "original-album", album.ID)
			require.Empty(t, checked.AlbumExternalID)
			require.Empty(t, checked.AlbumCountry)
			require.True(t, applyAlbumEnrichment(album, checked, true, true, false))
			require.Equal(t, 2003, album.Year)
			require.Empty(t, album.ExternalID)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestPrepareAlbumDoesNotPersistOtherReleasesIDOnCreate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	e := &Engine{entities: metadata.NewEntityResolver(db)}
	mock.ExpectQuery(`WHERE title_normalized = \$1 AND artist_id = \$2`).WithArgs("original", "artist").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectBegin()
	mock.ExpectPrepare(`INSERT INTO albums`).ExpectExec().WithArgs(
		sqlmock.AnyArg(), "Original", "artist", "", "user", sqlmock.AnyArg(), "original", "",
		2001, "Rock", nil, 0, float64(0), sqlmock.AnyArg(), sqlmock.AnyArg(),
	).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	album, checked, err := e.prepareAlbum(t.Context(), "Original", "artist", 2001, "Rock", &metadata.EnrichmentResult{
		Album: "Compilation", Source: "netease", AlbumExternalID: "other", AlbumCountry: "CN", Year: 2020,
	})
	require.NoError(t, err)
	require.Empty(t, album.ExternalID)
	require.Empty(t, checked.AlbumExternalID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAlbumEnrichmentAppliesUserFieldsToSoleAlbum(t *testing.T) {
	for _, tt := range []struct {
		name        string
		userAlbum   bool
		soleAlbum   bool
		wantChanged bool
	}{
		{name: "platform album does not constrain correction", soleAlbum: true, wantChanged: true},
		{name: "user selected a different album", userAlbum: true, soleAlbum: true},
		{name: "multiple linked albums"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			album := &domain.Album{Title: "Original", Year: 2001, Genre: "Pop"}
			enrichment := &metadata.EnrichmentResult{
				Album: "Compilation", Source: "netease", AlbumExternalID: "compilation-id",
				Year: 2003, Genre: "Rock", UserYear: true, UserGenre: true, UserAlbum: tt.userAlbum,
			}

			require.Equal(t, tt.wantChanged, applyAlbumEnrichment(album, enrichment, false, tt.soleAlbum, false))
			if tt.wantChanged {
				require.Equal(t, 2003, album.Year)
				require.Equal(t, "Rock", album.Genre)
			} else {
				require.Equal(t, 2001, album.Year)
				require.Equal(t, "Pop", album.Genre)
			}
			require.Equal(t, "Original", album.Title)
			require.Empty(t, album.ExternalID)
		})
	}
}
