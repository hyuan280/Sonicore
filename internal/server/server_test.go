package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/api/rest"
	"github.com/sonicore/server/internal/config"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/repository"
)

func TestPlaylistCreationCORSPreflight(t *testing.T) {
	router := mux.NewRouter()
	router.HandleFunc("/api/user/playlists", rest.NewUserDataHandler(nil, nil).CreatePlaylist).Methods(http.MethodPost)
	server := &http.Server{Handler: corsMiddleware(router)}
	request := httptest.NewRequest(http.MethodOptions, "/api/user/playlists", nil)
	request.Header.Set("Origin", "https://example.test")
	request.Header.Set("Access-Control-Request-Method", "POST")
	request.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, request)
	assert.Equal(t, http.StatusNoContent, response.Code)
	assert.Contains(t, response.Header().Get("Access-Control-Allow-Headers"), "Authorization")
	assert.Contains(t, response.Header().Get("Access-Control-Allow-Methods"), "POST")
}

func TestSystemWarningsHandlerRetainsSnapshotOnFailedOrConcurrentCheck(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	h := newSystemWarningsHandler([]config.SystemWarning{{Severity: config.SeverityError, Path: "/lyrics/library"}}, func(context.Context) ([]config.SystemWarning, error) {
		close(started)
		<-release
		return nil, errors.New("database unavailable")
	})
	first := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(first, httptest.NewRequest(http.MethodPost, "/", nil))
	}()
	<-started
	busy := httptest.NewRecorder()
	h.ServeHTTP(busy, httptest.NewRequest(http.MethodPost, "/", nil))
	close(release)
	<-done
	assert.Equal(t, http.StatusConflict, busy.Code)
	assert.Equal(t, http.StatusServiceUnavailable, first.Code)
	get := httptest.NewRecorder()
	h.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Equal(t, http.StatusOK, get.Code)
	assert.Contains(t, get.Body.String(), `"path":"/lyrics/library"`)
}

func TestCheckLogAppendDoesNotModifyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sonicore.log")
	require.NoError(t, checkLogAppend(path))
	require.NoFileExists(t, path)
	require.NoError(t, os.WriteFile(path, []byte("existing\n"), 0600))
	require.NoError(t, checkLogAppend(path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "existing\n", string(data))
	if os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(path, 0400))
		require.ErrorIs(t, checkLogAppend(path), os.ErrPermission)
	}
}

func TestSystemWarningsTimeoutDoesNotStartAnotherBlockedProbe(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	h := systemWarningsHandlerWithTimeout(nil, func(context.Context) ([]config.SystemWarning, error) {
		<-release
		return nil, nil
	}, 20*time.Millisecond)

	first := httptest.NewRecorder()
	h.ServeHTTP(first, httptest.NewRequest(http.MethodPost, "/", nil))
	require.Equal(t, http.StatusGatewayTimeout, first.Code)
	second := httptest.NewRecorder()
	h.ServeHTTP(second, httptest.NewRequest(http.MethodPost, "/", nil))
	require.Equal(t, http.StatusConflict, second.Code)
	for rec, code := range map[*httptest.ResponseRecorder]domain.ErrorCode{
		first:  domain.ErrAdminSystemCheckTimeout,
		second: domain.ErrAdminSystemCheckBusy,
	} {
		var body struct {
			Code  domain.ErrorCode `json:"code"`
			Error string           `json:"error"`
		}
		require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, code, body.Code)
		require.Equal(t, code.DefaultMessage(), body.Error)
	}
}

func TestSystemWarningsReportPluginReadAndLogAppendFailures(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses permission bits")
	}
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	base := t.TempDir()
	cfg := &config.Config{Data: config.DataConfig{
		DataDir: base, CacheDir: filepath.Join(base, "cache"),
		ImagesDir: filepath.Join(base, "images"), LyricsDir: filepath.Join(base, "lyrics"),
	}}
	pluginsDir := filepath.Join(base, "plugins")
	logPath := filepath.Join(base, "log", "plugins", "demo.log")
	require.NoError(t, os.Mkdir(pluginsDir, 0300))
	t.Cleanup(func() { require.NoError(t, os.Chmod(pluginsDir, 0755)) })
	require.NoError(t, config.CheckWritableDir(pluginsDir))
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0755))
	require.NoError(t, os.WriteFile(logPath, []byte("existing\n"), 0400))
	mock.ExpectQuery("FROM libraries ORDER BY name, id").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery("FROM plugin_instances WHERE installed").WithArgs(true).WillReturnRows(sqlmock.NewRows([]string{
		"id", "name", "version", "description", "source", "enabled", "status", "status_msg", "has_page", "installed", "dir", "update_available", "updated_at",
	}).AddRow("demo", "demo", "1.0.0", "", "local", true, "ok", "", false, true, "demo", false, time.Now()))

	warnings, err := systemWarnings(context.Background(), db, cfg)
	require.NoError(t, err)
	require.Len(t, warnings, 2)
	assert.Equal(t, pluginsDir, warnings[0].Path)
	assert.Contains(t, warnings[0].Message, "read directory")
	assert.Equal(t, logPath, warnings[1].Path)
	assert.Equal(t, config.SeverityWarning, warnings[1].Severity)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSystemWarningsReportLibraryPermissionAndClearOnRecheck(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permission bits")
	}
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	base := t.TempDir()
	cfg := &config.Config{Data: config.DataConfig{
		DataDir: base, CacheDir: filepath.Join(base, "cache"),
		ImagesDir: filepath.Join(base, "images"), LyricsDir: filepath.Join(base, "lyrics"),
	}}
	dir := filepath.Join(cfg.Data.LyricsDir, "lib-1")
	require.NoError(t, os.Mkdir(filepath.Join(base, "plugins"), 0755))
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.Chmod(dir, 0555))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, 0755)) })
	expectLibrary := func() {
		now := time.Now()
		mock.ExpectQuery("FROM libraries ORDER BY name, id").WillReturnRows(
			sqlmock.NewRows([]string{"id", "name", "path", "owner_id", "metadata_storage_mode", "scan_interval",
				"last_scanned_at", "last_scan_errors", "track_count", "duration", "created_at", "updated_at"}).
				AddRow("lib-1", "Music", "/music", "owner-1", "db", 0, nil, 0, 0, 0, now, now),
		)
		mock.ExpectQuery("FROM plugin_instances WHERE installed").WithArgs(true).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	}
	expectLibrary()
	warnings, err := systemWarnings(context.Background(), db, cfg)
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Equal(t, config.SeverityError, warnings[0].Severity)
	assert.Equal(t, "lib-1", warnings[0].LibraryID)
	assert.Equal(t, dir, warnings[0].Path)

	require.NoError(t, os.Chmod(dir, 0755))
	expectLibrary()
	warnings, err = systemWarnings(context.Background(), db, cfg)
	require.NoError(t, err)
	require.Empty(t, warnings)
	broken := filepath.Join(cfg.Data.ImagesDir, "lib-1")
	require.NoError(t, os.Symlink(filepath.Join(base, "missing"), broken))
	expectLibrary()
	warnings, err = systemWarnings(context.Background(), db, cfg)
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Equal(t, broken, warnings[0].Path)
	require.NoError(t, mock.ExpectationsWereMet())
}

func newMockSettingsRepo(t *testing.T) (*repository.SettingsRepo, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	return repository.NewSettingsRepo(db), mock
}

const getManyQuery = `SELECT key, value FROM server_settings WHERE category=$1 AND key = ANY($2)`

func TestCachedSettingsGetManyStablePresence(t *testing.T) {
	repo, mock := newMockSettingsRepo(t)
	c := newCachedSettings()

	// An absent key must stay out of the map, including on the second
	// (cache-served) call — presence must not flip once the entry is cached.
	mock.ExpectQuery(regexp.QuoteMeta(getManyQuery)).
		WillReturnRows(sqlmock.NewRows([]string{"key", "value"}))

	assert.Empty(t, c.getMany(repo, repository.CategorySource, "musicbrainz.enabled"))
	assert.Empty(t, c.getMany(repo, repository.CategorySource, "musicbrainz.enabled"), "presence must not flip after caching")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCachedSettingsGetManyTreatsEmptyAsAbsent(t *testing.T) {
	repo, mock := newMockSettingsRepo(t)
	c := newCachedSettings()

	mock.ExpectQuery(regexp.QuoteMeta(getManyQuery)).
		WillReturnRows(sqlmock.NewRows([]string{"key", "value"}).
			AddRow("source.musicbrainz.enabled", "true").
			AddRow("source.empty", ""))

	got := c.getMany(repo, repository.CategorySource, "musicbrainz.enabled", "empty")
	assert.Equal(t, map[string]string{"musicbrainz.enabled": "true"}, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCachedSettingsGetManyFailureOmitsKeys(t *testing.T) {
	repo, mock := newMockSettingsRepo(t)
	c := newCachedSettings()

	mock.ExpectQuery(regexp.QuoteMeta(getManyQuery)).
		WillReturnError(errors.New("db down"))

	assert.Empty(t, c.getMany(repo, repository.CategorySource, "musicbrainz.enabled"))
	require.NoError(t, mock.ExpectationsWereMet())
}
