package rest

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/lyrics"
)

// expectTrackFindByID mocks the three queries issued by TrackRepo.FindByID.
func expectTrackFindByID(mock sqlmock.Sqlmock, track *domain.Track) {
	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id = $1`)).
		WithArgs(track.ID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "library_id", "title", "cover_image_id",
			"duration", "bit_rate", "sample_rate", "channels",
			"file_path", "file_size", "file_format", "audio_codec", "external_id", "metadata_source", "external_ids", "acoust_id", "hash",
			"lyrics_mask", "lyrics_offset", "heat", "play_count", "last_played_at", "metadata", "version", "version_label", "created_at", "updated_at", "title_source"}).
			AddRow(track.ID, track.LibraryID, track.Title, track.CoverImageID,
				track.Duration, track.BitRate, track.SampleRate, track.Channels,
				track.FilePath, track.FileSize, track.FileFormat, track.AudioCodec, track.ExternalID, "musicbrainz", "{}", track.AcoustID, track.Hash,
				track.LyricsMask, track.LyricsOffset, track.Heat, track.PlayCount, track.LastPlayedAt, track.Metadata, track.Version, track.VersionLabel, track.CreatedAt, track.UpdatedAt, string(track.TitleSource)))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_albums ta`)).
		WithArgs(track.ID).
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "album_id", "track_number", "disc_number", "title", "cover_image_id"}))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM track_artists ta`)).
		WithArgs(track.ID).
		WillReturnRows(sqlmock.NewRows([]string{"track_id", "artist_id", "role", "sort_order", "name", "external_id", "metadata_source"}))
}

func newLyricsHandler(t *testing.T) (*LyricsHandler, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	return NewLyricsHandler(db, lyrics.NewStore(t.TempDir())), mock
}

func lyricsTestTrack() *domain.Track {
	now := time.Now()
	return &domain.Track{
		ID:           "t-001",
		LibraryID:    "lib-001",
		Title:        "Song",
		Duration:     200,
		FilePath:     "/m/song.mp3",
		FileSize:     1000,
		FileFormat:   "mp3",
		AudioCodec:   "mp3",
		Hash:         "h",
		LyricsMask:   lyrics.PriorityBit(lyrics.PriorityUser),
		LyricsOffset: 1.5,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

func lyricsGetRequest(trackID string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/lyrics?trackid="+trackID, nil)
	return req.WithContext(contextWithUserID(req.Context(), "u-001"))
}

func expectFindLyrics(mock sqlmock.Sqlmock, track *domain.Track) {
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id, library_id, lyrics_mask, lyrics_offset FROM tracks WHERE id=$1`)).
		WithArgs(track.ID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "library_id", "lyrics_mask", "lyrics_offset"}).
			AddRow(track.ID, track.LibraryID, track.LyricsMask, track.LyricsOffset))
}

func TestLyricsGetMissingTrackID(t *testing.T) {
	h, _ := newLyricsHandler(t)

	rec := httptest.NewRecorder()
	h.GetLyrics(rec, lyricsGetRequest(""))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Track ID is required")
}

func TestLyricsGetTrackNotFound(t *testing.T) {
	h, mock := newLyricsHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id=$1`)).
		WithArgs("missing").
		WillReturnError(sql.ErrNoRows)

	rec := httptest.NewRecorder()
	h.GetLyrics(rec, lyricsGetRequest("missing"))

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "Track not found")
}

func TestLyricsGetFound(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)

	legacy := filepath.Join(h.lyricsStore.Dir(), track.LibraryID, track.ID+"_p3.lrc")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0755))
	require.NoError(t, os.WriteFile(legacy, []byte("[00:01.00]line"), 0600))

	rec := httptest.NewRecorder()
	h.GetLyrics(rec, lyricsGetRequest(track.ID))

	assert.Equal(t, http.StatusOK, rec.Code)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "[00:01.00]line", body["lyrics"])
	assert.Equal(t, "lrc", body["format"])
	assert.Equal(t, float64(lyrics.PriorityBit(lyrics.PriorityUser)), body["lyrics_mask"])
	assert.Equal(t, 1.5, body["lyrics_offset"])
}

func TestLyricsGetNoLyricsReturnsEmpty(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)

	rec := httptest.NewRecorder()
	h.GetLyrics(rec, lyricsGetRequest(track.ID))

	assert.Equal(t, http.StatusOK, rec.Code)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "", body["lyrics"])
	assert.Equal(t, "", body["format"])
	assert.Equal(t, float64(0), body["lyrics_mask"])
}

func TestLyricsPlaybackRejectsNonMember(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	require.NoError(t, h.lyricsStore.Save(t.Context(), track.LibraryID, track.ID, lyrics.PriorityUser, "private lyrics"))
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)
	mock.ExpectQuery(regexp.QuoteMeta(`FROM library_members WHERE library_id = $1`)).
		WithArgs(track.LibraryID).
		WillReturnRows(sqlmock.NewRows([]string{"library_id", "user_id", "role", "joined_at"}))
	req := lyricsGetRequest(track.ID)
	rec := httptest.NewRecorder()
	h.GetLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "non-member")))
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotContains(t, rec.Body.String(), "private lyrics")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestLyricsSlotsIsolateReadErrors(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	track.LyricsMask |= lyrics.PriorityBit(lyrics.PrioritySidecar)
	path := filepath.Join(h.lyricsStore.Dir(), track.LibraryID, track.ID+"_p1.lyrics")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte("invalid header"), 0600))
	require.NoError(t, h.lyricsStore.Save(t.Context(), track.LibraryID, track.ID, lyrics.PriorityUser, "working lyrics"))
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)
	rec := httptest.NewRecorder()
	h.GetSlots(rec, lyricsGetRequest(track.ID))
	require.Equal(t, http.StatusOK, rec.Code)
	var response lyricsSlotsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.True(t, response.CanWrite)
	assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "user", response.ActiveSource)
	assert.Equal(t, "read_failed", response.Slots[lyrics.PrioritySidecar].Error)
	assert.Equal(t, "working lyrics", response.Slots[lyrics.PriorityUser].Lyrics)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSaveUserLyricsDatabaseFailureLeavesLegacyFileIntact(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	legacy := filepath.Join(h.lyricsStore.Dir(), track.LibraryID, track.ID+"_p3.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0755))
	require.NoError(t, os.WriteFile(legacy, []byte("old lyrics"), 0600))
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT 1 FROM tracks WHERE id=$1`)).WithArgs(track.ID).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE tracks SET lyrics_mask=lyrics_mask | $1::smallint WHERE id=$2 AND (lyrics_mask & $1::smallint)=0`)).
		WithArgs(lyrics.PriorityBit(lyrics.PriorityUser), track.ID).
		WillReturnError(context.Canceled)
	req := httptest.NewRequest(http.MethodPut, "/api/data/tracks/lyrics/user", strings.NewReader(`{"trackid":"t-001","lyrics":"new lyrics","format":"txt"}`))
	rec := httptest.NewRecorder()
	h.SaveUserLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	text, format, err := h.lyricsStore.ReadSlot(track.LibraryID, track.ID, lyrics.PriorityUser)
	require.NoError(t, err)
	assert.Equal(t, "old lyrics", text)
	assert.Equal(t, "txt", format)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestLyricsUploadRejectsInvalidUTF8BeforeDecoding(t *testing.T) {
	h, mock := newLyricsHandler(t)
	req := httptest.NewRequest(http.MethodPut, "/api/data/tracks/lyrics/user", strings.NewReader("{\"trackid\":\"t-001\",\"lyrics\":\"\xff\",\"format\":\"txt\"}"))
	rec := httptest.NewRecorder()
	h.SaveUserLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSaveUserLyricsDoesNotRecreateDeletedLibraryDirectory(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT 1 FROM tracks WHERE id=$1`)).WithArgs(track.ID).WillReturnError(sql.ErrNoRows)
	req := httptest.NewRequest(http.MethodPut, "/api/data/tracks/lyrics/user", strings.NewReader(`{"trackid":"t-001","lyrics":"lyrics","format":"txt"}`))
	rec := httptest.NewRecorder()
	h.SaveUserLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
	require.Equal(t, http.StatusNotFound, rec.Code)
	_, err := os.Stat(filepath.Join(h.lyricsStore.Dir(), track.LibraryID))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStrictLyricsSurrogateValidation(t *testing.T) {
	for _, raw := range []string{`"\ud800"`, `"\ude00"`, `"\ud800\u0041"`} {
		var text strictLyrics
		require.Error(t, json.Unmarshal([]byte(raw), &text))
	}
	for raw, want := range map[string]string{`"\ud83d\ude00"`: "😀", `"\ufffd"`: "�", `"\\ud800"`: `\ud800`} {
		var text strictLyrics
		require.NoError(t, json.Unmarshal([]byte(raw), &text))
		assert.Equal(t, want, string(text))
	}
}

func TestLyricsCopyRejectsInvalidContent(t *testing.T) {
	for name, text := range map[string]string{
		"oversized": strings.Repeat("x", maxUserLyricsBytes+1),
		"blank":     " \n\t", "NUL": "a\x00b", "invalid UTF-8": "\xff",
	} {
		t.Run(name, func(t *testing.T) {
			h, mock := newLyricsHandler(t)
			track := lyricsTestTrack()
			track.LyricsMask |= lyrics.PriorityBit(lyrics.PrioritySidecar)
			require.NoError(t, h.lyricsStore.Save(t.Context(), track.LibraryID, track.ID, lyrics.PrioritySidecar, text))
			expectFindLyrics(mock, track)
			expectOwnerCheck(mock)
			req := httptest.NewRequest(http.MethodPut, "/api/data/tracks/lyrics/user", strings.NewReader(`{"trackid":"t-001","source":"sidecar"}`))
			rec := httptest.NewRecorder()
			h.SaveUserLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), "Lyrics must be non-empty")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestLyricsGetReportsMissingFilesWithoutClearingMask(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	// mask claims user + network, but only the user file exists
	track.LyricsMask = lyrics.PriorityBit(lyrics.PriorityUser) | lyrics.PriorityBit(lyrics.PriorityNetwork)
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)

	require.NoError(t, h.lyricsStore.Save(context.Background(), track.LibraryID, track.ID, lyrics.PriorityUser, "user lyrics"))

	rec := httptest.NewRecorder()
	h.GetLyrics(rec, lyricsGetRequest(track.ID))

	assert.Equal(t, http.StatusOK, rec.Code)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, float64(lyrics.PriorityBit(lyrics.PriorityUser)), body["lyrics_mask"],
		"missing network bit reported in actual mask")
	assert.Equal(t, "user lyrics", body["lyrics"])
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestLyricsSlotsAndUseSource(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	track.LyricsMask = lyrics.PriorityBit(lyrics.PriorityNetwork) | lyrics.PriorityBit(lyrics.PriorityEmbedded)
	const online = "[00:02.00]online lyrics"
	require.NoError(t, h.lyricsStore.Save(t.Context(), track.LibraryID, track.ID, lyrics.PriorityNetwork, online))
	require.NoError(t, h.lyricsStore.Save(t.Context(), track.LibraryID, track.ID, lyrics.PriorityEmbedded, "embedded lyrics"))

	getSlots := func() lyricsSlotsResponse {
		t.Helper()
		expectFindLyrics(mock, track)
		expectOwnerCheck(mock)
		req := lyricsGetRequest(track.ID)
		rec := httptest.NewRecorder()
		h.GetSlots(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp lyricsSlotsResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp
	}
	resp := getSlots()
	assert.True(t, resp.CanWrite)
	require.Equal(t, "network", resp.ActiveSource)
	require.Equal(t, []lyricsSlot{
		{Source: "embedded", Lyrics: "embedded lyrics", Format: "txt"},
		{Source: "sidecar"},
		{Source: "network", Lyrics: online, Format: "lrc"},
		{Source: "user"},
	}, resp.Slots)

	save := func(payload string, asSiteAdmin bool) {
		t.Helper()
		expectFindLyrics(mock, track)
		if !asSiteAdmin {
			expectOwnerCheck(mock)
		}
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT 1 FROM tracks WHERE id=$1`)).WithArgs(track.ID).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
		mock.ExpectExec(regexp.QuoteMeta(`UPDATE tracks SET lyrics_mask=lyrics_mask | $1::smallint WHERE id=$2 AND (lyrics_mask & $1::smallint)=0`)).
			WithArgs(lyrics.PriorityBit(lyrics.PriorityUser), track.ID).WillReturnResult(sqlmock.NewResult(0, 1))
		req := httptest.NewRequest(http.MethodPut, "/api/data/tracks/lyrics/user", strings.NewReader(payload))
		rec := httptest.NewRecorder()
		ctx := contextWithUserID(req.Context(), "u-001")
		if asSiteAdmin {
			ctx = contextWithRole(contextWithUserID(req.Context(), "other-user"), "admin")
		}
		h.SaveUserLyrics(rec, req.WithContext(ctx))
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	}

	save(`{"trackid":"t-001","source":"embedded"}`, false)
	track.LyricsMask |= lyrics.PriorityBit(lyrics.PriorityUser)
	resp = getSlots()
	assert.Equal(t, "user", resp.ActiveSource)
	assert.Equal(t, lyricsSlot{Source: "user", Lyrics: "embedded lyrics", Format: "txt"}, resp.Slots[lyrics.PriorityUser])
	assert.Equal(t, online, resp.Slots[lyrics.PriorityNetwork].Lyrics)

	save(`{"trackid":"t-001","lyrics":"\ufeff[00:01.00]自定义歌词","format":"txt"}`, true)
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)
	rec := httptest.NewRecorder()
	h.GetLyrics(rec, lyricsGetRequest(track.ID))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "[00:01.00]自定义歌词")
	assert.Contains(t, rec.Body.String(), `"format":"txt"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSaveUserLyricsRejectsLibraryViewer(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT library_id, user_id, role, joined_at FROM library_members WHERE library_id = $1`)).
		WithArgs(track.LibraryID).
		WillReturnRows(sqlmock.NewRows([]string{"library_id", "user_id", "role", "joined_at"}).
			AddRow(track.LibraryID, "viewer", "viewer", time.Now()))
	req := httptest.NewRequest(http.MethodPut, "/api/data/tracks/lyrics/user", strings.NewReader(`{"trackid":"t-001","lyrics":"custom"}`))
	rec := httptest.NewRecorder()
	h.SaveUserLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "viewer")))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	_, _, err := h.lyricsStore.ReadSlot(track.LibraryID, track.ID, lyrics.PriorityUser)
	assert.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestLyricsSlotsPermissions(t *testing.T) {
	for _, tc := range []struct {
		name, siteRole, libraryRole string
		canWrite                    bool
	}{
		{"viewer", "user", "viewer", false},
		{"contributor", "user", "contributor", true},
		{"site admin without membership", "admin", "", true},
		{"super admin without membership", "super_admin", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, mock := newLyricsHandler(t)
			track := lyricsTestTrack()
			expectFindLyrics(mock, track)
			if tc.libraryRole != "" {
				expectOwnerCheck(mock)
				mock.ExpectQuery(regexp.QuoteMeta(`FROM library_members WHERE library_id = $1`)).
					WithArgs(track.LibraryID).
					WillReturnRows(sqlmock.NewRows([]string{"library_id", "user_id", "role", "joined_at"}).
						AddRow(track.LibraryID, "other-user", tc.libraryRole, time.Now()))
			}
			req := lyricsGetRequest(track.ID)
			ctx := contextWithRole(contextWithUserID(req.Context(), "other-user"), tc.siteRole)
			rec := httptest.NewRecorder()
			h.GetSlots(rec, req.WithContext(ctx))
			require.Equal(t, http.StatusOK, rec.Code)
			var resp lyricsSlotsResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			assert.Equal(t, tc.canWrite, resp.CanWrite)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestLyricsUpdateSuccess(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)

	mock.ExpectExec(regexp.QuoteMeta(`UPDATE tracks SET lyrics_offset=$1, updated_at=NOW() WHERE id=$2`)).
		WithArgs(2.5, "t-001").
		WillReturnResult(sqlmock.NewResult(0, 1))

	req := httptest.NewRequest(http.MethodPost, "/api/lyrics",
		strings.NewReader(`{"trackid":"t-001","offset":2.5}`))
	rec := httptest.NewRecorder()
	h.UpdateLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"lyrics_offset":2.5`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestLyricsUpdateInvalidBody(t *testing.T) {
	h, _ := newLyricsHandler(t)

	rec := httptest.NewRecorder()
	h.UpdateLyrics(rec, httptest.NewRequest(http.MethodPost, "/api/lyrics",
		strings.NewReader("not-json")))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Invalid request body")
}

func TestLyricsUpdateMissingTrackID(t *testing.T) {
	h, _ := newLyricsHandler(t)

	rec := httptest.NewRecorder()
	h.UpdateLyrics(rec, httptest.NewRequest(http.MethodPost, "/api/lyrics",
		strings.NewReader(`{"offset":1}`)))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Track ID is required")
}

func TestLyricsUpdateTrackNotFound(t *testing.T) {
	h, mock := newLyricsHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id=$1`)).
		WithArgs("missing").
		WillReturnError(sql.ErrNoRows)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/lyrics", strings.NewReader(`{"trackid":"missing","offset":1}`))
	h.UpdateLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "Track not found")
}

func TestLyricsUpdateLoadError(t *testing.T) {
	h, mock := newLyricsHandler(t)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM tracks WHERE id=$1`)).
		WithArgs("t-001").
		WillReturnError(sql.ErrConnDone)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/lyrics", strings.NewReader(`{"trackid":"t-001","offset":1}`))
	h.UpdateLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "Internal server error")
}

func TestLyricsUpdateOffsetError(t *testing.T) {
	h, mock := newLyricsHandler(t)
	track := lyricsTestTrack()
	expectFindLyrics(mock, track)
	expectOwnerCheck(mock)

	mock.ExpectExec(regexp.QuoteMeta(`UPDATE tracks SET lyrics_offset=$1, updated_at=NOW() WHERE id=$2`)).
		WillReturnError(sql.ErrConnDone)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/lyrics", strings.NewReader(`{"trackid":"t-001","offset":1}`))
	h.UpdateLyrics(rec, req.WithContext(contextWithUserID(req.Context(), "u-001")))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "Failed to update lyrics offset")
}
