package rest

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/infrastructure/metadata"
)

func newMetadataHandler(t *testing.T) (*MetadataHandler, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	return NewMetadataHandler(db, metadata.MBConfig{RateLimit: 10000, Enabled: true}, nil, nil, false, nil), mock
}

type busyMetadataLibrary struct{}

func (busyMetadataLibrary) TryBeginLibraryEdit(string) (func(), bool) { return nil, false }

func TestMetadataWritesRejectedBeforeSideEffects(t *testing.T) {
	h, mock := newMetadataHandler(t)
	h.LibraryEdits = busyMetadataLibrary{}
	for path, handler := range map[string]http.HandlerFunc{
		"save": h.Save, "identify": h.Identify, "reidentify": h.Reidentify,
	} {
		t.Run(path, func(t *testing.T) {
			if path == "identify" {
				mock.ExpectQuery(regexp.QuoteMeta(`SELECT library_id FROM tracks WHERE id=$1`)).
					WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"library_id"}).AddRow("lib-001"))
			} else {
				mock.ExpectQuery(regexp.QuoteMeta(`SELECT t.library_id, l.owner_id FROM tracks t JOIN libraries l ON l.id=t.library_id WHERE t.id=$1`)).
					WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"library_id", "owner_id"}).AddRow("lib-001", "u-owner"))
			}
			req := httptest.NewRequest(http.MethodPost, "/api/metadata/"+path, strings.NewReader(`{"track_id":"t-001","file_hash":"hash","external_id":"mbid-1"}`))
			res := httptest.NewRecorder()
			handler(res, req.WithContext(contextWithUserID(req.Context(), "u-001")))
			assert.Equal(t, http.StatusConflict, res.Code)
			assert.Contains(t, res.Body.String(), `"code":215`)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestMetadataSaveRegroupsSameExternalIDAcrossSources(t *testing.T) {
	h, mock := newMetadataHandler(t)
	const externalID = "shared-id"
	expectMBSettings(mock)
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).WithArgs("t-001").
		WillReturnRows(metadataTrackRowsWithIdentity("netease", externalID))
	mock.ExpectQuery(`FROM track_albums ta`).WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
	mock.ExpectQuery(`FROM track_artists ta`).WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
	mock.ExpectBegin()
	mock.ExpectQuery(`FROM artists WHERE name_normalized`).WithArgs("band").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "sort_name", "external_id", "metadata_source", "external_ids", "country", "biography", "cover_image_id", "created_at", "updated_at", "track_count", "roles"}).
			AddRow("a-1", "Band", "Band", "", "user", `{}`, "", "", nil, time.Now(), time.Now(), 0, ""))
	mock.ExpectExec(`UPDATE tracks SET`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM track_version_groups WHERE track_id = $1`)).WithArgs("t-001").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO obsolete_cover_files`).WithArgs("t-001").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM track_artists`).WithArgs("t-001").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectPrepare(`INSERT INTO track_artists`).ExpectExec().
		WithArgs("t-001", "a-1", "performer", 0).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO user_metadata`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT metadata_source FROM tracks WHERE id = $1`)).WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"metadata_source"}).AddRow("musicbrainz"))
	oldGroup := `DELETE FROM track_version_groups WHERE metadata_source = $1 AND external_id = $2 AND library_id = $3`
	mock.ExpectExec(regexp.QuoteMeta(oldGroup+` AND track_id = $4`)).
		WithArgs("netease", externalID, "lib-001", "t-001").WillReturnResult(sqlmock.NewResult(0, 1))
	groupMembers := regexp.QuoteMeta(`SELECT id FROM tracks WHERE metadata_source = $1 AND external_id = $2 AND library_id = $3`)
	resetVersion := regexp.QuoteMeta(`UPDATE tracks SET version = 0 WHERE id = $1`)
	mock.ExpectQuery(groupMembers).WithArgs("netease", externalID, "lib-001").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("t-old"))
	mock.ExpectExec(resetVersion).WithArgs("t-old").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(oldGroup)).WithArgs("netease", externalID, "lib-001").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(groupMembers).WithArgs("musicbrainz", externalID, "lib-001").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("t-001"))
	mock.ExpectExec(resetVersion).WithArgs("t-001").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT DISTINCT ta.album_id`).WithArgs("lib-001", "t-001", "netease", externalID, "musicbrainz", externalID).
		WillReturnRows(sqlmock.NewRows([]string{"album_id"}).AddRow("album-after-regroup"))
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM albums WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`)).
		WithArgs(pq.Array([]string{"album-after-regroup"})).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("album-after-regroup"))
	mock.ExpectExec(`UPDATE albums al`).WithArgs(pq.Array([]string{"album-after-regroup"})).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	req := httptest.NewRequest(http.MethodPost, "/api/metadata/save", strings.NewReader(
		`{"track_id":"t-001","file_hash":"h","track_external_id":"shared-id","source":"musicbrainz","artists":[{"name":"Band"}],"album":"Album","album_external_id":"release-id"}`))
	rec := httptest.NewRecorder()
	h.Save(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMetadataSaveRejectsEmptyAssociationLists(t *testing.T) {
	for _, field := range []string{"artists", "albums"} {
		t.Run(field, func(t *testing.T) {
			h, mock := newMetadataHandler(t)
			for _, trackID := range []string{"t-001", ""} {
				body := fmt.Sprintf(`{"track_id":%q,"file_hash":"h",%q:[]}`, trackID, field)
				req := httptest.NewRequest(http.MethodPost, "/api/metadata/save", strings.NewReader(body))
				rec := httptest.NewRecorder()
				h.Save(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
				require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestMetadataSaveRejectsSourceChangeWithoutExternalID(t *testing.T) {
	for _, input := range []string{
		`{"track_id":"t-001","file_hash":"h","source":"musicbrainz"}`,
		`{"track_id":"t-001","file_hash":"h","source":"musicbrainz","track_external_id":"  "}`,
	} {
		h, mock := newMetadataHandler(t)
		expectMBSettings(mock)
		for range 2 {
			mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).WithArgs("t-001").
				WillReturnRows(metadataTrackRowsWithIdentity("netease", "existing-id"))
			mock.ExpectQuery(`FROM track_albums ta`).WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
			mock.ExpectQuery(`FROM track_artists ta`).WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
		}

		req := httptest.NewRequest(http.MethodPost, "/api/metadata/save", strings.NewReader(input))
		rec := httptest.NewRecorder()
		h.Save(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.NoError(t, mock.ExpectationsWereMet())
	}
}

func TestMetadataSaveRollsBackWhenAlbumLinkWriteFails(t *testing.T) {
	h, mock := newMetadataHandler(t)
	expectMBSettings(mock)
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).WithArgs("t-001").
		WillReturnRows(metadataTrackRowsWithIdentity("musicbrainz", "shared-id"))
	mock.ExpectQuery(`FROM track_albums ta`).WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "album_id", "track_number", "disc_number", "title", "cover_image_id", "year", "genre"}).
			AddRow("t-001", "old-album", 1, 1, "Old album", nil, 0, ""))
	mock.ExpectQuery(`FROM track_artists ta`).WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
	mock.ExpectBegin()
	mock.ExpectQuery(`FROM artists WHERE name_normalized`).WithArgs("band").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "sort_name", "external_id", "metadata_source", "external_ids", "country", "biography", "cover_image_id", "created_at", "updated_at", "track_count", "roles"}).
			AddRow("a-1", "Band", "Band", "", "user", `{}`, "", "", nil, time.Now(), time.Now(), 0, ""))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM albums WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`)).
		WithArgs(pq.Array([]string{"old-album", "missing-album"})).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("old-album"))
	mock.ExpectExec(`UPDATE tracks SET`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM track_artists`).WithArgs("t-001").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectPrepare(`INSERT INTO track_artists`).ExpectExec().
		WithArgs("t-001", "a-1", "performer", 0).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT album_id FROM track_albums`).WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"album_id"}))
	mock.ExpectExec(`DELETE FROM track_albums`).WithArgs("t-001").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectPrepare(`INSERT INTO track_albums`).ExpectExec().
		WithArgs("t-001", "missing-album", 0, 1, 0).WillReturnError(&pq.Error{Code: "23503"})
	mock.ExpectRollback()

	req := httptest.NewRequest(http.MethodPost, "/api/metadata/save", strings.NewReader(
		`{"track_id":"t-001","file_hash":"h","track_external_id":"shared-id","source":"musicbrainz","title":"Edited","artists":[{"name":"Band"}],"album":"Album","album_external_id":"release-id","albums":[{"id":"missing-album"}]}`))
	rec := httptest.NewRecorder()
	h.Save(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

// expectMBSettings mocks the settings reads done by mbConfig() and
// newRegistry() (enabled switch, API URL, rate limit, NetEase switch).
func expectMBSettings(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT value FROM server_settings WHERE category=$1 AND key=$2`)).
		WithArgs("source", "source.musicbrainz.enabled").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT value FROM server_settings WHERE category=$1 AND key=$2`)).
		WithArgs("source", "source.musicbrainz.api_url").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT value FROM server_settings WHERE category=$1 AND key=$2`)).
		WithArgs("source", "source.musicbrainz.rate_limit").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT value FROM server_settings WHERE category=$1 AND key=$2`)).
		WithArgs("source", "source.netease.enabled").
		WillReturnError(sql.ErrNoRows)
}

func metadataTrackRowsWithIdentity(source, externalID string) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "library_id", "title", "cover_image_id",
		"duration", "bit_rate", "sample_rate", "channels",
		"file_path", "file_size", "file_format", "audio_codec", "external_id", "metadata_source", "external_ids", "acoust_id", "hash",
		"lyrics_mask", "lyrics_offset", "heat", "play_count", "last_played_at", "metadata", "version", "version_label", "created_at", "updated_at", "title_source"}).
		AddRow("t-001", "lib-001", "Song", nil, 200, 320, 44100, 2, "/m/song.flac", 1000, "flac", "flac", externalID, source, "{}", "", "h",
			0, 0, 0, 0, nil, nil, 1, "", time.Now(), time.Now(), "")
}

func metadataTrackRows() *sqlmock.Rows {
	return metadataTrackRowsWithIdentity("musicbrainz", "")
}

// newMBTestServer starts a fake MusicBrainz API server for metadata handlers.
func newMBTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func TestMetadataIdentifyUnauthorized(t *testing.T) {
	h, _ := newMetadataHandler(t)

	rec := httptest.NewRecorder()
	h.Identify(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/identify",
		strings.NewReader(`{"track_id":"t-001","external_id":"mbid-1"}`)))

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestMetadataIdentifyMissingParams(t *testing.T) {
	h, _ := newMetadataHandler(t)

	req := httptest.NewRequest(http.MethodPost, "/api/metadata/identify", strings.NewReader(`{"track_id":"t-001"}`))
	rec := httptest.NewRecorder()
	h.Identify(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Invalid request")
}

func TestMetadataIdentifyTrackNotFound(t *testing.T) {
	h, mock := newMetadataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).
		WithArgs("missing").
		WillReturnError(sql.ErrNoRows)

	req := httptest.NewRequest(http.MethodPost, "/api/metadata/identify",
		strings.NewReader(`{"track_id":"missing","external_id":"mbid-1"}`))
	rec := httptest.NewRecorder()
	h.Identify(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestMetadataIdentifySuccess(t *testing.T) {
	h, mock := newMetadataHandler(t)
	srv := newMBTestServer(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/recording/mbid-9":
			fmt.Fprint(w, `{"id":"mbid-9","title":"Song (Live)",
				"artist-credit":[{"name":"Band","artist":{"id":"a-9","country":"FR"}}],
				"releases":[{"id":"rel-9","title":"Album","date":"2005-03-01","status":"Official"}]}`)
		case "/release/rel-9":
			fmt.Fprint(w, `{"id":"rel-9","tags":[{"name":"pop","count":4}]}`)
		case "/artist/a-9":
			fmt.Fprint(w, `{"id":"a-9","tags":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	h.mbCfg.APIURL = srv.URL

	// trackRepo.FindByID runs BEFORE the resolver is built
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).
		WithArgs("t-001").
		WillReturnRows(metadataTrackRows())
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_albums ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "album_id", "track_number", "disc_number", "title", "cover_image_id", "year", "genre"}).
			AddRow("t-001", "alb-1", 1, 1, "Album", nil, 0, ""))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}).
			AddRow("t-001", "art-1", "performer", 0, "Band", "", "musicbrainz"))

	// mbConfig settings reads (when the resolver is created)
	expectMBSettings(mock)

	// Identification updates track fields without touching album links.
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`title=$20, title_source=$21 WHERE id=$18`)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	// LoadTrackArtists for artist external id update
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}).
			AddRow("t-001", "art-1", "performer", 0, "Band", "", "musicbrainz"))
	// artistRepo.FindByID
	mock.ExpectQuery(regexp.QuoteMeta(`FROM artists WHERE id = $1`)).
		WithArgs("art-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "sort_name", "external_id", "metadata_source", "external_ids", "country", "biography", "cover_image_id", "track_count", "created_at", "updated_at", "roles"}).
			AddRow("art-1", "Band", "Band", "", "musicbrainz", `{}`, "", "", nil, time.Now(), time.Now(), 0, ""))
	// artistRepo.Update
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE artists SET name=$1, sort_name=$2, external_id=$3, metadata_source=$4, external_ids=$5,
		 name_normalized=$6, country=$7, biography=$8, cover_image_id=$9, updated_at=NOW()
		 WHERE id=$10`)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	// albumRepo.FindByID
	mock.ExpectQuery(regexp.QuoteMeta(`FROM albums WHERE id = $1`)).
		WithArgs("alb-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "title", "artist_id", "external_id", "metadata_source", "external_ids", "country", "year", "genre", "cover_image_id", "song_count", "duration", "created_at", "updated_at"}).
			AddRow("alb-1", "Album", "art-1", "", "musicbrainz", `{}`, "", 0, "", nil, 0, 0.0, time.Now(), time.Now()))
	// albumRepo.Update
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE albums SET title=$1, artist_id=$2, external_id=$3, metadata_source=$4, external_ids=$5,
		 title_normalized=$6, country=$7, year=$8, genre=$9,
		 cover_image_id=$10, song_count=$11, duration=$12, updated_at=NOW()
		 WHERE id=$13`)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	req := httptest.NewRequest(http.MethodPost, "/api/metadata/identify",
		strings.NewReader(`{"track_id":"t-001","external_id":"mbid-9"}`))
	rec := httptest.NewRecorder()
	h.Identify(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"external_id":"mbid-9"`)
	assert.Contains(t, rec.Body.String(), `"title":"Song"`, "paren suffix trimmed")
	assert.Contains(t, rec.Body.String(), `"artist":"Band"`)
	assert.Contains(t, rec.Body.String(), `"year":2005`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMetadataReidentifyUnauthorized(t *testing.T) {
	h, _ := newMetadataHandler(t)

	rec := httptest.NewRecorder()
	h.Reidentify(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/reidentify",
		strings.NewReader(`{"track_id":"t-001"}`)))

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestMetadataReidentifyMissingTrackID(t *testing.T) {
	h, _ := newMetadataHandler(t)

	req := httptest.NewRequest(http.MethodPost, "/api/metadata/reidentify", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	h.Reidentify(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestMetadataReidentifyProbeFails(t *testing.T) {
	h, mock := newMetadataHandler(t)

	// track find
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).
		WithArgs("t-001").
		WillReturnRows(metadataTrackRows())
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_albums ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "album_id", "track_number", "disc_number", "title", "cover_image_id"}))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}))

	// file does not exist → metadata.Probe fails
	req := httptest.NewRequest(http.MethodPost, "/api/metadata/reidentify",
		strings.NewReader(`{"track_id":"t-001"}`))
	rec := httptest.NewRecorder()
	h.Reidentify(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "Failed to probe file")
}

func TestMetadataSearchArtistMissingName(t *testing.T) {
	h, _ := newMetadataHandler(t)

	rec := httptest.NewRecorder()
	h.SearchArtist(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search-artist", strings.NewReader(`{}`)))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Name is required")
}

func TestMetadataSearchArtistSuccess(t *testing.T) {
	h, mock := newMetadataHandler(t)
	srv := newMBTestServer(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"artists":[{"id":"a-1","name":"Band","country":"GB","type":"Group"}]}`)
	})
	h.mbCfg.APIURL = srv.URL
	expectMBSettings(mock)

	rec := httptest.NewRecorder()
	h.SearchArtist(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search-artist",
		strings.NewReader(`{"name":"Band"}`)))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"name":"Band"`)
	assert.Contains(t, rec.Body.String(), `"external_id":"a-1"`)
}

func TestMetadataSearchReleaseMissingName(t *testing.T) {
	h, _ := newMetadataHandler(t)

	rec := httptest.NewRecorder()
	h.SearchRelease(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search-release", strings.NewReader(`{}`)))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestMetadataSearchReleaseSuccess(t *testing.T) {
	h, mock := newMetadataHandler(t)
	srv := newMBTestServer(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"releases":[{"id":"rel-1","title":"Album","status":"Official",
			"artist-credit":[{"name":"Band"}]}]}`)
	})
	h.mbCfg.APIURL = srv.URL
	expectMBSettings(mock)

	rec := httptest.NewRecorder()
	h.SearchRelease(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search-release",
		strings.NewReader(`{"name":"Album"}`)))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"external_id":"rel-1"`)
	// query text prepended as unmatched entry (external id empty) plus the matched one
	assert.Equal(t, 2, strings.Count(rec.Body.String(), `"title":"Album"`))
	assert.Contains(t, rec.Body.String(), `"external_id":""`)
}

func TestMetadataSearchTrackInvalidBody(t *testing.T) {
	h, _ := newMetadataHandler(t)

	rec := httptest.NewRecorder()
	h.SearchTrack(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search-track",
		strings.NewReader("not-json")))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestMetadataSearchTrackRejectsBlankExternalID(t *testing.T) {
	// Invalid IDs must be rejected before attempting to load the track.
	h := &MetadataHandler{}
	for _, id := range []string{"", "  \t\n"} {
		body := fmt.Sprintf(`{"track_id":"t-001","external_id":%q}`, id)
		rec := httptest.NewRecorder()
		h.SearchTrack(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search/track", strings.NewReader(body)))
		assert.Equal(t, http.StatusBadRequest, rec.Code, "external ID: %q", id)
		assert.Contains(t, rec.Body.String(), "Invalid request")
	}
}

func TestMetadataSearchTrackExplicitIDUsesRequestedSource(t *testing.T) {
	h, mock := newMetadataHandler(t)
	const id = "fcbcdc39-8851-4efc-a02a-ab0e13be224f"
	h.mbCfg.APIURL = newMBTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/recording/"+id, r.URL.Path)
		fmt.Fprintf(w, `{"id":%q,"title":"Source title"}`, id)
	}).URL

	// The requested ID has the same string as the stored ID, but in a
	// different namespace. A manual lookup must not reuse the stored track.
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).
		WithArgs("t-001").WillReturnRows(metadataTrackRowsWithIdentity("user", id))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_albums ta`)).
		WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
	expectMBSettings(mock)
	request := fmt.Sprintf(`{"track_id":"t-001","external_id":%q,"source":" MusicBrainz "}`, " "+id+" ")
	rec := httptest.NewRecorder()
	h.SearchTrack(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search/track", strings.NewReader(request)))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, fmt.Sprintf(`{"matched":true,"file_hash":"h","title":"Source title","track_external_id":%q,"source":"musicbrainz","artists":null,"album":"","album_external_id":"","year":0,"genre":""}`, id), rec.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMetadataTrackArtistsKeepTheirSources(t *testing.T) {
	h, mock := newMetadataHandler(t)
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}).
			AddRow("t-001", "a-1", "performer", 0, "Band", "6452", "netease").
			AddRow("t-001", "a-2", "performer", 1, "Guest", "mbid-2", "musicbrainz"))

	artists := h.buildTrackArtists(t.Context(), "t-001")
	require.Len(t, artists, 2)
	assert.Equal(t, "6452", artists[0]["external_id"])
	assert.Equal(t, "netease", artists[0]["source"])
	assert.Equal(t, "mbid-2", artists[1]["external_id"])
	assert.Equal(t, "musicbrainz", artists[1]["source"])
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMetadataSearchTrackTitleRequired(t *testing.T) {
	h, mock := newMetadataHandler(t)

	// no track_id, no external_id → falls through to title check
	rec := httptest.NewRecorder()
	h.SearchTrack(rec, httptest.NewRequest(http.MethodPost, "/api/metadata/search-track",
		strings.NewReader(`{}`)))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Invalid request")
	require.NoError(t, mock.ExpectationsWereMet())
}
