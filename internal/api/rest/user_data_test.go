package rest

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
)

func newUserDataHandler(t *testing.T) (*UserDataHandler, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	return NewUserDataHandler(db, nil), mock
}

func udRequest(method, path, body, userID string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if userID != "" {
		req = req.WithContext(contextWithUserID(req.Context(), userID))
	}
	return req
}

// ---- Favorites ----

func TestListFavoritesUnauthorized(t *testing.T) {
	h, _ := newUserDataHandler(t)

	rec := httptest.NewRecorder()
	h.ListFavorites(rec, httptest.NewRequest(http.MethodGet, "/api/user/favorites", nil))

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestListFavoritesZeroPerPage(t *testing.T) {
	h, mock := newUserDataHandler(t)

	rec := httptest.NewRecorder()
	h.ListFavorites(rec, udRequest(http.MethodGet, "/api/user/favorites?per_page=0", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"items":[]`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListFavoritesAlbumType(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM favorites WHERE user_id = $1 AND ($2 = '' OR item_type = $2) ORDER BY created_at DESC`)).
		WithArgs("u-001", "album").
		WillReturnRows(sqlmock.NewRows([]string{"item_type", "item_id", "created_at"}).
			AddRow("album", "alb-1", time.Now()).
			AddRow("album", "alb-2", time.Now()))

	rec := httptest.NewRecorder()
	h.ListFavorites(rec, udRequest(http.MethodGet, "/api/user/favorites?type=album", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"item_id":"alb-1"`)
	assert.Contains(t, rec.Body.String(), `"item_id":"alb-2"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListFavoritesTrackType(t *testing.T) {
	h, mock := newUserDataHandler(t)

	// COUNT query
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(DISTINCT CASE`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	// main query
	mock.ExpectQuery(regexp.QuoteMeta(`t.version ASC, f.created_at DESC, f.item_id ASC ) t ORDER BY t.heat DESC, t.title, t.item_id LIMIT $2 OFFSET $3`)).
		WithArgs("u-001", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"item_type", "item_id", "created_at", "title", "album_title", "album_id", "duration", "file_format", "cover_image_id", "version", "version_label", "external_id", "metadata_source", "heat"}).
			AddRow("track", "t-001", time.Now(), "Song", "Album", "alb-1", 200.0, "mp3", nil, 1, "", "", "musicbrainz", 42))
	// loadTrackArtistsBulk
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}).
			AddRow("t-001", "art-1", "performer", 0, "Band", "", "musicbrainz"))

	rec := httptest.NewRecorder()
	h.ListFavorites(rec, udRequest(http.MethodGet, "/api/user/favorites?type=track&sort=heat", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"title":"Song"`)
	assert.Contains(t, rec.Body.String(), `"artists"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListFavoritesTrackSearchSorted(t *testing.T) {
	h, mock := newUserDataHandler(t)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(DISTINCT CASE`)).
		WithArgs("u-001", "%Song%").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery(regexp.QuoteMeta(`t.version ASC, f.created_at DESC, f.item_id ASC ) t ORDER BY t.play_count DESC, t.title, t.item_id LIMIT $3 OFFSET $4`)).
		WithArgs("u-001", "%Song%", 10, 0).
		WillReturnRows(sqlmock.NewRows([]string{"item_id"}))

	rec := httptest.NewRecorder()
	h.ListFavorites(rec, udRequest(http.MethodGet, "/api/user/favorites?type=track&q=Song&sort=plays", "", "u-001"))
	assert.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddFavoritesSuccess(t *testing.T) {
	h, mock := newUserDataHandler(t)

	// expandTrackVersions: FindByUserID
	mock.ExpectQuery(regexp.QuoteMeta(`WHERE lm.user_id = $1`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "path", "owner_id", "metadata_storage_mode", "scan_interval",
			"last_scanned_at", "last_scan_errors", "track_count", "duration", "created_at", "updated_at"}).
			AddRow("lib-001", "L", "/m", "u-001", "database", "", nil, 0, 0, 0.0, time.Now(), time.Now()))
	// track has no external id → passes through
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT external_id, metadata_source FROM tracks WHERE id = $1 AND external_id != '' AND library_id = ANY($2)`)).
		WithArgs("t-001", sqlmock.AnyArg()).
		WillReturnError(sql.ErrNoRows)
	// library_id lookup
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT library_id FROM tracks WHERE id = $1`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"library_id"}).AddRow("lib-001"))
	// INSERT favorite
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO favorites`)).
		WillReturnResult(sqlmock.NewResult(1, 1))

	rec := httptest.NewRecorder()
	h.AddFavorites(rec, udRequest(http.MethodPost, "/api/user/favorites",
		`{"item_type":"track","item_ids":["t-001"]}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "favorited")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddFavoritesExpandsVersions(t *testing.T) {
	h, mock := newUserDataHandler(t)

	// expandTrackVersions: FindByUserID
	mock.ExpectQuery(regexp.QuoteMeta(`WHERE lm.user_id = $1`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "path", "owner_id", "metadata_storage_mode", "scan_interval",
			"last_scanned_at", "last_scan_errors", "track_count", "duration", "created_at", "updated_at"}).
			AddRow("lib-001", "L", "/m", "u-001", "database", "", nil, 0, 0, 0.0, time.Now(), time.Now()))
	// track has external id
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT external_id, metadata_source FROM tracks WHERE id = $1 AND external_id != '' AND library_id = ANY($2)`)).
		WithArgs("t-001", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"external_id", "metadata_source"}).AddRow("mbid-1", "musicbrainz"))
	// expand: SELECT ids with same external id → t-001 + t-002
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM tracks WHERE external_id = $1 AND metadata_source = $2 AND library_id = ANY($3)`)).
		WithArgs("mbid-1", "musicbrainz", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("t-001").AddRow("t-002"))

	// two library lookups + two inserts
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT library_id FROM tracks WHERE id = $1`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"library_id"}).AddRow("lib-001"))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO favorites`)).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT library_id FROM tracks WHERE id = $1`)).
		WithArgs("t-002").
		WillReturnRows(sqlmock.NewRows([]string{"library_id"}).AddRow("lib-001"))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO favorites`)).
		WillReturnResult(sqlmock.NewResult(1, 1))

	rec := httptest.NewRecorder()
	h.AddFavorites(rec, udRequest(http.MethodPost, "/api/user/favorites",
		`{"item_type":"track","item_ids":["t-001"]}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRemoveFavorites(t *testing.T) {
	h, mock := newUserDataHandler(t)

	// non-track item type → expandTrackVersions passes through
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM favorites WHERE user_id = $1 AND item_type = $2 AND item_id = $3`)).
		WithArgs("u-001", "album", "alb-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	rec := httptest.NewRecorder()
	h.RemoveFavorites(rec, udRequest(http.MethodPost, "/api/user/favorites/remove",
		`{"item_type":"album","item_ids":["alb-1"]}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "removed")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckFavorites(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT item_id FROM favorites WHERE user_id = $1 AND item_type = 'track' AND item_id = ANY($2)`)).
		WithArgs("u-001", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"item_id"}).AddRow("t-001"))

	rec := httptest.NewRecorder()
	h.CheckFavorites(rec, udRequest(http.MethodPost, "/api/user/favorites/check",
		`{"ids":["t-001","t-002"]}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"t-001":true`)
	assert.NotContains(t, rec.Body.String(), "t-002", "not-favorited ids are absent from the map")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckFavoritesEmpty(t *testing.T) {
	h, _ := newUserDataHandler(t)

	rec := httptest.NewRecorder()
	h.CheckFavorites(rec, udRequest(http.MethodPost, "/api/user/favorites/check", `{"ids":[]}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"favorites":{}`)
}

func TestCheckFavoritesQueryFailure(t *testing.T) {
	h, mock := newUserDataHandler(t)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT item_id FROM favorites WHERE user_id = $1 AND item_type = 'track' AND item_id = ANY($2)`)).
		WithArgs("u-001", sqlmock.AnyArg()).
		WillReturnError(sql.ErrConnDone)

	rec := httptest.NewRecorder()
	h.CheckFavorites(rec, udRequest(http.MethodPost, "/api/user/favorites/check", `{"ids":["t-001"]}`, "u-001"))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---- History ----

func TestListHistory(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM play_history WHERE user_id = $1`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT ph.id, ph.track_id, ph.played_at,`)+`.*`+regexp.QuoteMeta(`ORDER BY ph.played_at DESC, ph.id LIMIT $2 OFFSET $3`)).
		WithArgs("u-001", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "track_id", "played_at", "title", "album_title", "album_id", "duration", "file_format", "cover_image_id", "heat"}).
			AddRow("h-1", "t-001", time.Now(), "Song", "Album", "alb-1", 200.0, "mp3", nil, 7))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}))

	rec := httptest.NewRecorder()
	h.ListHistory(rec, udRequest(http.MethodGet, "/api/user/history?sort=recent", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"title":"Song"`)
	assert.Contains(t, rec.Body.String(), `"total":1`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddHistory(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT library_id, duration FROM tracks WHERE id = $1`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"library_id", "duration"}).AddRow("lib-001", 200.0))
	// permission check: user owns the library
	mock.ExpectQuery(regexp.QuoteMeta(`FROM libraries WHERE id = $1`)).
		WithArgs("lib-001").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "path", "owner_id", "metadata_storage_mode", "scan_interval",
			"last_scanned_at", "last_scan_errors", "track_count", "duration", "created_at", "updated_at"}).
			AddRow("lib-001", "L", "/m", "u-001", "database", "", nil, 0, 0, 0.0, time.Now(), time.Now()))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO play_history (id, user_id, track_id, library_id, played_at)
		 VALUES ($1, $2, $3, $4, NOW())
		 ON CONFLICT (user_id, track_id) DO UPDATE
		 SET library_id = EXCLUDED.library_id, played_at = GREATEST(play_history.played_at, EXCLUDED.played_at)`)+"$").
		WithArgs(sqlmock.AnyArg(), "u-001", "t-001", "lib-001").
		WillReturnResult(sqlmock.NewResult(1, 1))

	rec := httptest.NewRecorder()
	h.AddHistory(rec, udRequest(http.MethodPost, "/api/user/history",
		`{"track_id":"t-001"}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "recorded")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddHistoryTrackNotFound(t *testing.T) {
	h, mock := newUserDataHandler(t)

	// The track is resolved before any history write, so a missing track has no
	// side effect.
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT library_id, duration FROM tracks WHERE id = $1`)).
		WithArgs("missing").
		WillReturnError(sql.ErrNoRows)

	rec := httptest.NewRecorder()
	h.AddHistory(rec, udRequest(http.MethodPost, "/api/user/history",
		`{"track_id":"missing"}`, "u-001"))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "Track not found")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRemoveHistoryItems(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM play_history WHERE id = ANY($1) AND user_id = $2`)).
		WithArgs(sqlmock.AnyArg(), "u-001").
		WillReturnResult(sqlmock.NewResult(0, 1))

	rec := httptest.NewRecorder()
	h.RemoveHistoryItems(rec, udRequest(http.MethodPost, "/api/user/history/remove",
		`{"ids":["h-1"]}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRemoveHistoryItemsEmpty(t *testing.T) {
	h, _ := newUserDataHandler(t)

	rec := httptest.NewRecorder()
	h.RemoveHistoryItems(rec, udRequest(http.MethodPost, "/api/user/history/remove", `{"ids":[]}`, "u-001"))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// ---- Playlists ----

func TestListPlaylists(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(`WITH readable_libraries .*JOIN tracks .*JOIN readable_libraries .*FROM playlists p WHERE p.owner_id`).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "track_ids", "is_public", "created_at", "track_count"}).
			AddRow("pl-1", "Mix", []byte(`["t-1","hidden"]`), true, time.Now(), 1))

	rec := httptest.NewRecorder()
	h.ListPlaylists(rec, udRequest(http.MethodGet, "/api/user/playlists", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"name":"Mix"`)
	assert.Contains(t, rec.Body.String(), `"track_count":1`)
	assert.Contains(t, rec.Body.String(), `"track_ids":["t-1","hidden"]`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreatePlaylist(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	expectPlaylistOwnerLock(mock)
	expectPlaylistNameCheck(mock, "Road Trip", false)
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO playlists`)).
		WithArgs(sqlmock.AnyArg(), "Road Trip", "u-001", false, `[]`, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	rec := httptest.NewRecorder()
	h.CreatePlaylist(rec, udRequest(http.MethodPost, "/api/user/playlists",
		`{"name":"Road Trip"}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"status":"created"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func expectPlaylistOwnerLock(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`SELECT id FROM users .* FOR NO KEY UPDATE`).WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("u-001"))
}

func expectPlaylistNameCheck(mock sqlmock.Sqlmock, name string, exists bool) {
	mock.ExpectQuery(`SELECT EXISTS .* FROM playlists WHERE owner_id`).WithArgs("u-001", name, "").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(exists))
}

func TestCreatePlaylistRejectsDuplicateName(t *testing.T) {
	h, mock := newUserDataHandler(t)
	mock.ExpectBegin()
	expectPlaylistOwnerLock(mock)
	expectPlaylistNameCheck(mock, "Mix", true)
	mock.ExpectRollback()
	rec := httptest.NewRecorder()
	h.CreatePlaylist(rec, udRequest(http.MethodPost, "/api/user/playlists", `{"name":"Mix"}`, "u-001"))
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), `"code":315`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreatePlaylistWithTracks(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	expectPlaylistOwnerLock(mock)
	expectPlaylistNameCheck(mock, "Road Trip", false)
	mock.ExpectQuery(`SELECT count\(\*\) FILTER .*ORDER BY id FOR NO KEY UPDATE`).
		WithArgs(`{"t-2","t-1"}`, `{"t-2","t-1"}`, "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO playlists`)).
		WithArgs(sqlmock.AnyArg(), "Road Trip", "u-001", false, `["t-2","t-1"]`, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO track_events`)).
		WithArgs(sqlmock.AnyArg(), `{"t-2","t-1"}`, sqlmock.AnyArg(), "u-001", domain.HeatEventPlaylistAdd, domain.HeatWeightPlaylistAdd).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	rec := httptest.NewRecorder()
	req := udRequest(http.MethodPost, "/api/user/playlists",
		`{"name":"Road Trip","track_ids":["t-2","t-1","t-2"]}`, "u-001")
	h.CreatePlaylist(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"status":"created"`)
	assert.Contains(t, rec.Body.String(), `"track_ids":["t-2","t-1"]`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreatePlaylistRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		code int
	}{
		{"oversized body", `{"name":"Mix"}` + strings.Repeat(" ", maxPlaylistCreationBody), http.StatusRequestEntityTooLarge},
		{"too many entries before deduplication", `{"name":"Mix","track_ids":[` + strings.Repeat(`"t-1",`, maxPlaylistCreationTracks) + `"t-1"]}`, http.StatusRequestEntityTooLarge},
		{"empty track", `{"name":"Mix","track_ids":[""]}`, http.StatusBadRequest},
		{"null track", `{"name":"Mix","track_ids":[null]}`, http.StatusBadRequest},
		{"missing name", `{}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newUserDataHandler(t)
			rec := httptest.NewRecorder()
			h.CreatePlaylist(rec, udRequest(http.MethodPost, "/api/user/playlists", tc.body, "u-001"))
			assert.Equal(t, tc.code, rec.Code)
		})
	}
}

func TestCreatePlaylistRejectsMissingOrInaccessibleTracks(t *testing.T) {
	h, mock := newUserDataHandler(t)
	mock.ExpectBegin()
	expectPlaylistOwnerLock(mock)
	expectPlaylistNameCheck(mock, "Mix", false)
	mock.ExpectQuery(`SELECT count\(\*\).*l.owner_id = \$3 OR EXISTS.*lm.user_id = \$3`).
		WithArgs(`{"t-1","t-2"}`, `{"t-1","t-2"}`, "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectRollback()

	rec := httptest.NewRecorder()
	h.CreatePlaylist(rec, udRequest(http.MethodPost, "/api/user/playlists",
		`{"name":"Mix","track_ids":["t-1","t-2"]}`, "u-001"))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreatePlaylistRollsBackOnHeatFailure(t *testing.T) {
	h, mock := newUserDataHandler(t)
	mock.ExpectBegin()
	expectPlaylistOwnerLock(mock)
	expectPlaylistNameCheck(mock, "Mix", false)
	mock.ExpectQuery(`SELECT count\(\*\)`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectExec(`INSERT INTO playlists`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(`INSERT INTO track_events`).WillReturnError(errors.New("heat write failed"))
	mock.ExpectRollback()

	rec := httptest.NewRecorder()
	h.CreatePlaylist(rec, udRequest(http.MethodPost, "/api/user/playlists",
		`{"name":"Mix","track_ids":["t-1"]}`, "u-001"))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetPlaylistEmptyTracks(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	mock.ExpectQuery(`FROM playlists WHERE id = .*owner_id`).WithArgs("pl-1", "u-001", false).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "owner_id", "is_public", "track_ids", "created_at", "updated_at"}).
			AddRow("pl-1", "Mix", "u-001", false, `[]`, time.Now(), time.Now()))
	mock.ExpectCommit()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/api/user/playlists/pl-1", nil),
		map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.GetPlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"name":"Mix"`)
	assert.Contains(t, rec.Body.String(), `"tracks":null`, "empty playlist yields nil tracks")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetPlaylistNotFound(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	mock.ExpectQuery(`FROM playlists WHERE id = .*owner_id`).WithArgs("nope", "u-001", false).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/api/user/playlists/nope", nil),
		map[string]string{"id": "nope"})
	rec := httptest.NewRecorder()
	h.GetPlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusNotFound, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetPlaylistZeroPerPage(t *testing.T) {
	h, mock := newUserDataHandler(t)
	mock.ExpectBegin()
	mock.ExpectQuery(`FROM playlists WHERE id = .*owner_id`).WithArgs("pl-1", "u-001", false).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "owner_id", "is_public", "track_ids", "created_at", "updated_at"}).
			AddRow("pl-1", "Mix", "u-001", false, `["deleted","t-1"]`, time.Now(), time.Now()))
	mock.ExpectQuery(`FROM libraries l WHERE l.owner_id`).WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("lib-1"))
	mock.ExpectQuery(`WITH ORDINALITY .*JOIN tracks .*t.library_id = ANY`).
		WithArgs(`{"deleted","t-1"}`, `{"lib-1"}`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("t-1"))
	mock.ExpectCommit()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/api/user/playlists/pl-1?per_page=0", nil),
		map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.GetPlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"tracks":[]`)
	assert.Contains(t, rec.Body.String(), `"total":1`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDeletePlaylist(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`DELETE FROM playlists WHERE id = $1 AND owner_id = $2 RETURNING track_ids`)).
		WithArgs("pl-1", "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow([]byte(`["t-001"]`)))
	mock.ExpectExec(`ORDER BY id FOR NO KEY UPDATE.*UPDATE tracks t SET heat`).
		WithArgs(`{"pl:pl-1:t-001"}`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodDelete, "/api/user/playlists/pl-1", nil),
		map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.DeletePlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDeletePlaylistRollsBackWhenHeatReversalFails(t *testing.T) {
	h, mock := newUserDataHandler(t)
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`DELETE FROM playlists WHERE id = $1 AND owner_id = $2 RETURNING track_ids`)).
		WithArgs("pl-1", "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow([]byte(`["t-001"]`)))
	mock.ExpectExec(`UPDATE tracks t SET heat`).WillReturnError(errors.New("heat reversal failed"))
	mock.ExpectRollback()

	req := mux.SetURLVars(udRequest(http.MethodDelete, "/api/user/playlists/pl-1", "", "u-001"), map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.DeletePlaylist(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddTrackToPlaylistAlreadyExists(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT track_ids FROM playlists WHERE id = $1 AND owner_id = $2 FOR UPDATE`)).
		WithArgs("pl-1", "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow([]byte(`["t-001"]`)))
	mock.ExpectCommit()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/api/user/playlists/pl-1/tracks",
		strings.NewReader(`{"track_id":"t-001"}`)), map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.AddTrackToPlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "already exists")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddTrackToPlaylistSuccess(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT track_ids FROM playlists WHERE id = $1 AND owner_id = $2 FOR UPDATE`)).
		WithArgs("pl-1", "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow([]byte(`["t-001"]`)))
	mock.ExpectQuery(`SELECT count\(\*\) FILTER .*ORDER BY id FOR NO KEY UPDATE`).
		WithArgs(`{"t-002"}`, `{"t-002"}`, "u-001").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE playlists SET track_ids = $1, updated_at = NOW() WHERE id = $2`)).
		WithArgs(`["t-001","t-002"]`, "pl-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO track_events`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/api/user/playlists/pl-1/tracks",
		strings.NewReader(`{"track_id":"t-002"}`)), map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.AddTrackToPlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "added")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddTracksToPlaylistDeduplicates(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT track_ids FROM playlists WHERE id = $1 AND owner_id = $2 FOR UPDATE`)).
		WithArgs("pl-1", "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow([]byte(`["t-001"]`)))
	mock.ExpectQuery(`SELECT count\(\*\) FILTER .*ORDER BY id FOR NO KEY UPDATE`).
		WithArgs(`{"t-002","t-003"}`, `{"t-002","t-003"}`, "u-001").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE playlists SET track_ids = $1, updated_at = NOW() WHERE id = $2`)).
		WithArgs(`["t-001","t-002","t-003"]`, "pl-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO track_events`).
		WithArgs(sqlmock.AnyArg(), `{"t-002","t-003"}`, `{"pl:pl-1:t-002","pl:pl-1:t-003"}`, "u-001", domain.HeatEventPlaylistAdd, domain.HeatWeightPlaylistAdd).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/api/user/playlists/pl-1/tracks/batch",
		strings.NewReader(`{"track_ids":["t-001","t-002","t-003","t-002"]}`)), map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.AddTracksToPlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRemoveTracksFromPlaylist(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT track_ids FROM playlists WHERE id = $1 AND owner_id = $2 FOR UPDATE`)).
		WithArgs("pl-1", "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow([]byte(`["t-001","t-002"]`)))
	mock.ExpectQuery(`SELECT count\(\*\) FILTER .*ORDER BY id FOR NO KEY UPDATE`).
		WithArgs(`{"t-001"}`, `{}`, "u-001").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE playlists SET track_ids = $1, updated_at = NOW() WHERE id = $2`)).
		WithArgs(`["t-002"]`, "pl-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`ORDER BY id FOR NO KEY UPDATE.*UPDATE tracks t SET heat`).
		WithArgs(`{"pl:pl-1:t-001"}`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	req := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/api/user/playlists/pl-1/tracks/remove",
		strings.NewReader(`{"track_ids":["t-001"]}`)), map[string]string{"id": "pl-1"})
	rec := httptest.NewRecorder()
	h.RemoveTracksFromPlaylist(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "removed")
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---- Settings ----

func TestUserDataGetSettings(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT key, value FROM user_settings WHERE user_id = $1`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"key", "value"}).
			AddRow("theme", "dark").
			AddRow("lang", "zh"))

	rec := httptest.NewRecorder()
	h.GetSettings(rec, udRequest(http.MethodGet, "/api/user/settings", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"theme":"dark"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserDataUpdateSettings(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO user_settings (user_id, key, value) VALUES ($1, $2, $3) ON CONFLICT (user_id, key) DO UPDATE SET value = $3`)).
		WithArgs("u-001", "theme", "light").
		WillReturnResult(sqlmock.NewResult(0, 1))

	rec := httptest.NewRecorder()
	h.UpdateSettings(rec, udRequest(http.MethodPut, "/api/user/settings", `{"theme":"light"}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "saved")
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---- Queue ----

func TestSaveQueue(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO user_settings (user_id, key, value) VALUES ($1, $2, $3) ON CONFLICT (user_id, key) DO UPDATE SET value = $3`)).
		WithArgs("u-001", "player_queue", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))

	rec := httptest.NewRecorder()
	h.SaveQueue(rec, udRequest(http.MethodPost, "/api/user/queue",
		`{"track_ids":["t-001"],"queue_idx":0,"mode":"normal"}`, "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetQueueEmpty(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT value FROM user_settings WHERE user_id = $1 AND key = 'player_queue'`)).
		WithArgs("u-001").
		WillReturnError(sql.ErrNoRows)

	rec := httptest.NewRecorder()
	h.GetQueue(rec, udRequest(http.MethodGet, "/api/user/queue", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"queue":null`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetQueueWithTracks(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`SELECT value FROM user_settings WHERE user_id = $1 AND key = 'player_queue'`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"value"}).
			AddRow(`{"track_ids":["t-001"],"queue_idx":0,"shuffle_order":[],"shuffle_idx":0,"mode":"normal"}`))
	mock.ExpectQuery(regexp.QuoteMeta(`ORDER BY array_position($1::text[], t.id)`)).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "title", "artist", "album_title", "album_id", "duration", "file_format", "cover_image_id", "track_number", "disc_number", "version", "version_label", "external_id", "metadata_source"}).
			AddRow("t-001", "Song", "Band", "Album", "alb-1", 200.0, "mp3", nil, 1, 1, 1, "", "", "musicbrainz"))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs("t-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}))

	rec := httptest.NewRecorder()
	h.GetQueue(rec, udRequest(http.MethodGet, "/api/user/queue", "", "u-001"))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"title":"Song"`)
	assert.Contains(t, rec.Body.String(), `"queue_idx":0`)
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---- expandTrackVersions (white-box) ----

func TestExpandTrackVersionsNonTrack(t *testing.T) {
	h, _ := newUserDataHandler(t)

	ids := h.expandTrackVersions(t.Context(), "u-001", "album", []string{"alb-1", "alb-1"})
	assert.Equal(t, []string{"alb-1", "alb-1"}, ids, "non-track passes through untouched")
}

func TestExpandTrackVersionsNoLibraries(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`WHERE lm.user_id = $1`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "path", "owner_id", "metadata_storage_mode", "scan_interval",
			"last_scanned_at", "last_scan_errors", "track_count", "duration", "created_at", "updated_at"}))

	ids := h.expandTrackVersions(t.Context(), "u-001", "track", []string{"t-001"})
	assert.Equal(t, []string{"t-001"}, ids)
}

func TestExpandTrackVersionsNoMBID(t *testing.T) {
	h, mock := newUserDataHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`WHERE lm.user_id = $1`)).
		WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "path", "owner_id", "metadata_storage_mode", "scan_interval",
			"last_scanned_at", "last_scan_errors", "track_count", "duration", "created_at", "updated_at"}).
			AddRow("lib-001", "L", "/m", "u-001", "database", "", nil, 0, 0, 0.0, time.Now(), time.Now()))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT external_id, metadata_source FROM tracks WHERE id = $1 AND external_id != '' AND library_id = ANY($2)`)).
		WithArgs("t-001", sqlmock.AnyArg()).
		WillReturnError(sql.ErrNoRows)

	ids := h.expandTrackVersions(t.Context(), "u-001", "track", []string{"t-001"})
	assert.Equal(t, []string{"t-001"}, ids)
}
