package rest

import (
	"bytes"
	"context"
	"database/sql"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/core/domain"
)

func TestCoverPreviewCacheLocationAndCleanup(t *testing.T) {
	cacheDir, imagesDir := t.TempDir(), t.TempDir()
	h := NewCoverHandler(nil, imagesDir, cacheDir, nil, nil)
	id, err := h.previews.add("user", "track", "embedded", "", []byte("preview"))
	require.NoError(t, err)
	preview := h.previews.items[id].path
	require.Equal(t, filepath.Join(cacheDir, "images", "cover-previews"), filepath.Dir(preview))

	require.NoError(t, SweepCoverPreviewFiles(cacheDir))
	require.FileExists(t, preview)

	old := time.Now().Add(-2 * coverPreviewTTL)
	require.NoError(t, os.Chtimes(preview, old, old))
	require.NoError(t, SweepCoverPreviewFiles(cacheDir))
	require.NoFileExists(t, preview)
}

func TestCoverPreviewOnlyOpensForItsUserAndTrack(t *testing.T) {
	p := coverPreviews{dir: t.TempDir(), items: make(map[string]coverPreview)}
	id, err := p.add("user", "track", "embedded", "", []byte("candidate"))
	require.NoError(t, err)

	_, _, err = p.open(id, "other-user", "track", "")
	require.ErrorIs(t, err, os.ErrNotExist)
	_, _, err = p.open(id, "user", "other-track", "")
	require.ErrorIs(t, err, os.ErrNotExist)

	file, source, err := p.open(id, "user", "track", "")
	require.NoError(t, err)
	defer file.Close()
	data, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "embedded", source)
	require.Equal(t, "candidate", string(data))
}

func TestCoverPreviewReservationsBoundWorkAndReuseResults(t *testing.T) {
	p := coverPreviews{dir: t.TempDir(), items: make(map[string]coverPreview)}
	var releases []func()
	for i := 0; i < maxGeneratingCoverPreviews; i++ {
		_, release, err := p.reserve("user", strconv.Itoa(i), "embedded", "")
		require.NoError(t, err)
		releases = append(releases, release)
	}
	_, _, err := p.reserve("user", "extra", "embedded", "")
	require.ErrorIs(t, err, errCoverPreviewsFull)
	id, err := p.add("user", "0", "embedded", "", []byte("preview"))
	require.NoError(t, err)
	releases[0]()
	reused, release, err := p.reserve("user", "0", "embedded", "")
	require.NoError(t, err)
	require.Nil(t, release)
	require.Equal(t, id, reused)
	_, release, err = p.reserve("user", "extra", "embedded", "")
	require.NoError(t, err)
	release()
	for _, release := range releases[1:] {
		release()
	}
}

func TestCoverPreviewCacheEvictsOldestAndRejectsChangedMetadata(t *testing.T) {
	p := coverPreviews{dir: t.TempDir(), items: make(map[string]coverPreview)}
	oldest, err := p.add("user", "track", "network", "old-query", []byte("preview"))
	require.NoError(t, err)
	for i := 1; i < maxCoverPreviews; i++ {
		_, err := p.add("other-user", strconv.Itoa(i), "embedded", "", []byte("preview"))
		require.NoError(t, err)
	}
	_, _, err = p.open(oldest, "user", "track", "new-query")
	require.ErrorIs(t, err, os.ErrNotExist)
	id, release, err := p.reserve("user", "track", "network", "new-query")
	require.NoError(t, err)
	defer release()
	require.Empty(t, id)
	_, _, err = p.open(oldest, "user", "track", "old-query")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestSaveCoverUsesPreparedPreviewWithoutUploadingImage(t *testing.T) {
	h, mock, _, dir := newCoverHandler(t)
	track := &domain.Track{ID: "track", LibraryID: "lib"}
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil))
	id, err := h.previews.add("editor", track.ID, "embedded", "", data.Bytes())
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPut, "/cover?preview="+id, nil)
	ctx := context.WithValue(req.Context(), middleware.CtxUserID, "editor")
	ctx = context.WithValue(ctx, middleware.CtxUserRole, string(domain.RoleAdmin))
	req = mux.SetURLVars(req.WithContext(ctx), map[string]string{"trackId": track.ID})

	expectTrackFindByID(mock, track)
	mock.ExpectQuery(`FROM images WHERE id = \(SELECT cover_image_id`).WithArgs(track.ID).WillReturnError(sql.ErrNoRows)
	for _, ext := range []string{"jpg", "png"} {
		mock.ExpectQuery(`FROM images WHERE owner_type = \$1 AND path = \$2`).
			WithArgs("album", filepath.Join(dir, track.LibraryID, "track_"+track.ID+"."+ext)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
	}
	mock.ExpectExec(`INSERT INTO obsolete_cover_files`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT cover_image_id FROM tracks`).WithArgs(track.ID, track.LibraryID, nil).
		WillReturnRows(sqlmock.NewRows([]string{"cover_image_id"}).AddRow(nil))
	mock.ExpectExec(`INSERT INTO images`).WithArgs(sqlmock.AnyArg(), track.LibraryID, "track", track.ID,
		"embedded", sqlmock.AnyArg(), "jpeg", 32, 32, data.Len(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE images SET manually_selected=TRUE`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE tracks SET cover_image_id`).WithArgs(sqlmock.AnyArg(), track.ID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM obsolete_cover_files WHERE path = ANY`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	response := httptest.NewRecorder()
	h.SaveCover(response, req)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "cover_image_id")
	files, err := os.ReadDir(filepath.Join(dir, track.LibraryID))
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Regexp(t, `^track_track_[0-9a-f]{26}\.jpg$`, files[0].Name())
	stored, err := os.ReadFile(filepath.Join(dir, track.LibraryID, files[0].Name()))
	require.NoError(t, err)
	require.Equal(t, data.Bytes(), stored)
	require.NoError(t, mock.ExpectationsWereMet())
}

type unreadCoverBody struct{ read bool }

func (b *unreadCoverBody) Read([]byte) (int, error) {
	b.read = true
	return 0, io.EOF
}

func TestSaveCoverRejectsFullCapacityBeforeReadingBody(t *testing.T) {
	h, mock, _, _ := newCoverHandler(t)
	track := &domain.Track{ID: "track", LibraryID: "lib"}
	for range cap(h.saveSlots) {
		h.saveSlots <- struct{}{}
	}
	body := &unreadCoverBody{}
	req := httptest.NewRequest(http.MethodPut, "/cover", body)
	ctx := context.WithValue(req.Context(), middleware.CtxUserID, "editor")
	ctx = context.WithValue(ctx, middleware.CtxUserRole, string(domain.RoleAdmin))
	req = mux.SetURLVars(req.WithContext(ctx), map[string]string{"trackId": track.ID})
	expectTrackFindByID(mock, track)

	response := httptest.NewRecorder()
	h.SaveCover(response, req)
	require.Equal(t, http.StatusTooManyRequests, response.Code)
	assertCodedError(t, response, domain.ErrCoverSaveBusy)
	require.False(t, body.read)
	require.NoError(t, mock.ExpectationsWereMet())
}
