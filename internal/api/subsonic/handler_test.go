package subsonic

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/auth"
)

func TestBearerAuthorizationUsesValidatedUserSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stateError error
		want       string
	}{
		{"regular user cannot stream", nil, `"code":50`},
		{"database unavailable", sql.ErrConnDone, `"code":0`},
		{"user missing", sql.ErrNoRows, `"code":40`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			jwt := auth.NewJWTService("test-secret", "1h")
			token, err := jwt.Generate("u-001", "alice", domain.RoleUser, 1)
			require.NoError(t, err)
			query := mock.ExpectQuery(regexp.QuoteMeta(`SELECT id, username, email, role, auth_version FROM users WHERE id=$1`)).WithArgs("u-001")
			if tc.stateError == nil {
				query.WillReturnRows(sqlmock.NewRows([]string{"id", "username", "email", "role", "auth_version"}).
					AddRow("u-001", "alice", "a@example.test", "user", 1))
			} else {
				query.WillReturnError(tc.stateError)
			}
			req := httptest.NewRequest(http.MethodGet, "/rest/stream.view?f=json", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			NewHandler(db, jwt, nil, nil, nil).ServeHTTP(rec, req)
			require.Contains(t, rec.Body.String(), tc.want)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUpdateUserReportsFailureForCombinedProfileAndRoleWrite(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	jwt := auth.NewJWTService("test-secret", "1h")
	token, err := jwt.Generate("root", "root", domain.RoleSuperAdmin, 1)
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id, username, email, role, auth_version FROM users WHERE id=$1`)).
		WithArgs("root").WillReturnRows(sqlmock.NewRows([]string{"id", "username", "email", "role", "auth_version"}).
		AddRow("root", "root", "root@example.test", "super_admin", 1))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM users WHERE username = $1`)).WithArgs("alice").
		WillReturnRows(sqlmock.NewRows([]string{"id", "username", "email", "password_hash", "role", "avatar_format", "created_at", "updated_at"}).
			AddRow("u-001", "alice", "a@example.test", "hash", "user", "", time.Now(), time.Now()))
	mock.ExpectExec(`UPDATE users SET email=.*role=.*auth_version=auth_version\+CASE`).
		WithArgs("u-001", "root@example.test", "admin", "super_admin").WillReturnError(sql.ErrConnDone)
	req := httptest.NewRequest(http.MethodGet, "/rest/updateUser.view?f=json&username=alice&email=root%40example.test&admin=true", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	NewHandler(db, jwt, nil, nil, nil).ServeHTTP(rec, req)
	require.Contains(t, rec.Body.String(), `"status":"failed"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreatePlaylistWithIDReplacesOwnedTracks(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	jwt := auth.NewJWTService("test-secret", "1h")
	token, err := jwt.Generate("u-001", "alice", domain.RoleUser, 1)
	require.NoError(t, err)
	mock.ExpectQuery(`SELECT id, username, email, role, auth_version FROM users`).WithArgs("u-001").
		WillReturnRows(sqlmock.NewRows([]string{"id", "username", "email", "role", "auth_version"}).AddRow("u-001", "alice", "a@example.test", "user", 1))
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT track_ids FROM playlists WHERE id = \$1 AND owner_id = \$2 FOR UPDATE`).
		WithArgs("pl-1", "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow(`["old","kept"]`))
	mock.ExpectQuery(`SELECT count\(\*\) FILTER .*ORDER BY id FOR NO KEY UPDATE`).
		WithArgs(`{"new","old"}`, `{"new"}`, "u-001").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectExec(`UPDATE playlists SET track_ids`).WithArgs(`["kept","new"]`, "pl-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM track_events`).WithArgs(`{"pl:pl-1:old"}`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO track_events`).
		WithArgs(sqlmock.AnyArg(), `{"new"}`, `{"pl:pl-1:new"}`, "u-001", domain.HeatEventPlaylistAdd, domain.HeatWeightPlaylistAdd).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	req := httptest.NewRequest(http.MethodPost, "/rest/createPlaylist.view?f=json&playlistId=pl-1", strings.NewReader("songId=kept&songId=new&songId=new"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	NewHandler(db, jwt, nil, nil, nil).ServeHTTP(rec, req)
	require.Contains(t, rec.Body.String(), `"status":"ok"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPlaylistReplacementRejectsMalformedForm(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/rest/createPlaylist.view?f=json&playlistId=pl-1", strings.NewReader("songId=%ZZ"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	NewHandler(nil, nil, nil, nil, nil).ServeHTTP(rec, req)
	require.Contains(t, rec.Body.String(), `"status":"failed"`)
	require.Contains(t, rec.Body.String(), "invalid playlist parameters")
}

func TestPlaylistReplacementRejectsExplicitEmptySongID(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/rest/createPlaylist.view?f=json&playlistId=pl-1&songId=", nil)
	rec := httptest.NewRecorder()
	NewHandler(nil, nil, nil, nil, nil).createPlaylist(req.Context(), rec, req, &domain.User{ID: "u-001"}, req.URL.Query())
	require.Contains(t, rec.Body.String(), `"status":"failed"`)
	require.Contains(t, rec.Body.String(), "invalid song ID")
}

func TestGetPlaylistReturnsTracksInStoredOrder(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	now := time.Now()
	mock.ExpectQuery(`FROM playlists WHERE id = \$1`).WithArgs("pl-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "owner_id", "is_public", "track_ids", "created_at", "updated_at"}).
			AddRow("pl-1", "Mix", "u-001", false, `["b","a"]`, now, now))
	tracks := sqlmock.NewRows([]string{
		"id", "library_id", "title", "cover_image_id", "duration", "bit_rate", "sample_rate", "channels",
		"file_path", "file_size", "file_format", "audio_codec", "external_id", "metadata_source", "external_ids", "acoust_id", "hash",
		"lyrics_mask", "lyrics_offset", "heat", "play_count", "last_played_at", "metadata", "version", "version_label", "created_at", "updated_at", "title_source",
	})
	for _, id := range []string{"a", "b"} {
		tracks.AddRow(id, "lib", id, nil, 180, 320, 44100, 2, "track.mp3", 1000, "mp3", "mp3", "", "", `{}`, "", "", 0, 0, 0, 0, nil, nil, 1, "", now, now, "embedded")
	}
	mock.ExpectQuery(`FROM tracks WHERE id = ANY`).WithArgs(`{"b","a"}`).WillReturnRows(tracks)
	mock.ExpectQuery(`FROM track_albums ta`).WillReturnRows(sqlmock.NewRows([]string{"track_id"}))
	mock.ExpectQuery(`FROM track_artists ta`).WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}).
		AddRow("a", "artist-1", "main", 0, "Artist", "", "").
		AddRow("b", "artist-1", "main", 0, "Artist", "", ""))
	data := NewHandler(db, nil, nil, nil, nil).getPlaylist(t.Context(), &domain.User{ID: "u-001"}, url.Values{"id": {"pl-1"}})
	entries := data["playlist"].(map[string]interface{})["entry"].([]map[string]interface{})
	require.Len(t, entries, 2)
	require.Equal(t, "b", entries[0]["id"])
	require.Equal(t, "a", entries[1]["id"])
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreatePlaylistDoesNotFallBackToAnUnnamedImport(t *testing.T) {
	for _, tc := range []struct {
		name, id, message string
	}{
		{"no ID or name", "", "missing name"},
		{"unknown or unowned ID", "pl-other", "playlist not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			if tc.id != "" {
				mock.ExpectBegin()
				mock.ExpectQuery(`SELECT track_ids FROM playlists .* FOR UPDATE`).
					WithArgs(tc.id, "u-001").WillReturnError(sql.ErrNoRows)
				mock.ExpectRollback()
			}
			req := httptest.NewRequest(http.MethodGet, "/rest/createPlaylist.view?f=json", nil)
			rec := httptest.NewRecorder()
			NewHandler(db, nil, nil, nil, nil).createPlaylist(req.Context(), rec, req, &domain.User{ID: "u-001"}, url.Values{
				"playlistId": {tc.id},
			})
			require.Contains(t, rec.Body.String(), `"status":"failed"`)
			require.Contains(t, rec.Body.String(), tc.message)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
