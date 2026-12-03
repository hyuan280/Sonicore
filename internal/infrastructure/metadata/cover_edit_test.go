package metadata

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/port"
)

type capturedCoverPaths struct{ paths []string }

func (p *capturedCoverPaths) Match(value driver.Value) bool {
	return pq.Array(&p.paths).Scan(value) == nil
}

func (p *capturedCoverPaths) originalMatcher() sqlmock.Argument {
	return coverOriginalMatcher{p}
}

type coverOriginalMatcher struct{ paths *capturedCoverPaths }

func (m coverOriginalMatcher) Match(value driver.Value) bool {
	for _, path := range m.paths.paths {
		if strings.HasPrefix(filepath.Base(path), "track_track_") && !strings.HasSuffix(path, "_64.jpg") {
			return value == path
		}
	}
	return false
}

func TestNetworkCoverPreviewSearchesEnabledSourcesWithoutExternalID(t *testing.T) {
	called := false
	provider := &fakeSource{name: "platform", enabled: true, caps: port.FieldCoverURL,
		search: func(_ context.Context, query port.MetadataQuery) ([]port.MetadataCandidate, error) {
			called = true
			require.Equal(t, "Song", query.Title)
			require.Equal(t, "Album", query.Album)
			return nil, nil
		},
	}
	manager := &CoverManager{newRegistry: func() *Registry { return NewRegistry(provider) }}
	track := &domain.Track{Title: "Song", Albums: []*domain.TrackAlbum{{Album: &domain.Album{Title: "Album"}}}}
	require.True(t, manager.HasNetworkCoverSource())
	_, err := manager.PreviewTrackCover(t.Context(), track, "network")
	require.ErrorIs(t, err, ErrNoCover)
	require.True(t, called)
}

func TestCoverQueryRanksSameTitleByPerformer(t *testing.T) {
	track := &domain.Track{Title: "Same Song", Artists: []*domain.TrackArtist{
		{Role: "composer", Artist: &domain.Artist{Name: "Composer"}},
		{Role: "performer", Artist: &domain.Artist{Name: "Right Artist"}},
	}}
	wrong := neTrack("1", track.Title, "Wrong Artist", "")
	right := neTrack("2", track.Title, "Right Artist", "")
	source := &neteaseSource{enabled: true, provider: &fakeNeteaseProvider{search: func(_ context.Context, query string, _, _ int) ([]port.PlatformTrack, int, error) {
		require.Contains(t, query, "Right Artist")
		return []port.PlatformTrack{wrong, right}, 2, nil
	}}}
	matches, err := source.SearchCandidates(t.Context(), trackCoverQuery(track, nil))
	require.NoError(t, err)
	require.Len(t, matches, 2)
	require.Equal(t, right.TrackID, matches[0].ExternalID)
}

func TestNetworkCoverPreservesCoverProviderError(t *testing.T) {
	outage := errors.New("cover provider unavailable")
	coverSource := &fakeSource{name: "cover", enabled: true, caps: port.FieldCoverURL,
		search: func(context.Context, port.MetadataQuery) ([]port.MetadataCandidate, error) { return nil, outage }}
	metadataSource := &fakeSource{name: "metadata", enabled: true,
		search: func(context.Context, port.MetadataQuery) ([]port.MetadataCandidate, error) {
			t.Error("searched a provider without cover support")
			return nil, nil
		}}
	m := &CoverManager{newRegistry: func() *Registry { return NewRegistry(metadataSource, coverSource) }}
	_, err := m.findNetworkCover(t.Context(), port.MetadataQuery{Title: "Song"})
	require.ErrorIs(t, err, outage)
}

func TestCoverUploadRejectsGIF(t *testing.T) {
	var data bytes.Buffer
	require.NoError(t, gif.Encode(&data, image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Black}), nil))
	_, err := ReadCoverUpload(&data)
	require.ErrorIs(t, err, ErrInvalidCover)
}

func TestSweepCoverStagingFilesKeepsRecentWrites(t *testing.T) {
	m := &CoverManager{imagesDir: t.TempDir()}
	stale := filepath.Join(m.imagesDir, ".cover-stage-abandoned")
	recent := filepath.Join(m.imagesDir, ".cover-stage-active")
	final := filepath.Join(m.imagesDir, "track_final.jpg")
	for _, path := range []string{stale, recent, final} {
		require.NoError(t, os.WriteFile(path, []byte("cover"), 0600))
	}
	old := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))
	require.NoError(t, os.Chtimes(final, old, old))
	require.NoError(t, m.SweepCoverStagingFiles(t.Context()))
	require.NoFileExists(t, stale)
	require.FileExists(t, recent)
	require.FileExists(t, final)
}

func TestCoverUploadNormalizesJPEGOrientation(t *testing.T) {
	var jpegData bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpegData, image.NewRGBA(image.Rect(0, 0, 96, 48)), nil))
	// Big-endian TIFF: one IFD0 entry, orientation = 6 (90° clockwise).
	exif := []byte("Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	input := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, byte(len(exif) + 2)}, exif...)
	input = append(input, jpegData.Bytes()[2:]...)
	output, err := ReadCoverUpload(bytes.NewReader(input))
	require.NoError(t, err)
	require.EqualValues(t, 1, jpegOrientation(output))
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(output))
	require.NoError(t, err)
	require.Equal(t, 48, cfg.Width)
	require.Equal(t, 96, cfg.Height)
}

func TestEnsureTrackCoverRestoresManualThumbnail(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewCoverManager(t.TempDir(), db, nil)
	original := filepath.Join(m.imagesDir, "original.jpg")
	thumb := filepath.Join(m.imagesDir, "thumb.jpg")
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 128, 128)), nil))
	require.NoError(t, os.WriteFile(original, data.Bytes(), 0600))
	id := "image"
	mock.ExpectQuery(`FROM images WHERE id = \(SELECT cover_image_id`).WithArgs("track").WillReturnRows(
		sqlmock.NewRows([]string{"id", "library_id", "owner_type", "owner_id", "source", "path", "format", "width", "height", "size", "hash", "variants", "created_at", "updated_at", "manually_selected"}).
			AddRow(id, "lib", "track", "track", "user", original, "jpeg", 128, 128, data.Len(), "hash", `[{"path":"`+thumb+`","width":64,"height":64}]`, time.Now(), time.Now(), true))
	// Force scans still protect a manual cover, even without usable audio.
	require.NoError(t, m.EnsureTrackCover(t.Context(), "lib", &domain.Track{ID: "track", CoverImageID: &id}, nil, true, true))
	f, err := os.Open(thumb)
	require.NoError(t, err)
	defer f.Close()
	cfg, err := jpeg.DecodeConfig(f)
	require.NoError(t, err)
	require.Equal(t, 64, cfg.Width)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestEnsureTrackCoverStopsWhenTrackWasDeleted(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewCoverManager(t.TempDir(), db, nil)
	mock.ExpectQuery(`FROM images WHERE id = \(SELECT cover_image_id`).WithArgs("deleted").WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM tracks`).WithArgs("deleted").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	err = m.EnsureTrackCover(t.Context(), "lib", &domain.Track{ID: "deleted"}, nil, true, true)
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.NoDirExists(t, filepath.Join(m.imagesDir, "lib"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestObsoleteCoverCleanupKeepsSharedPathUntilLastReference(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewCoverManager(t.TempDir(), db, nil)
	path := filepath.Join(m.imagesDir, "old.jpg")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0600))
	for _, shared := range []bool{true, false} {
		mock.ExpectQuery(`SELECT path FROM obsolete_cover_files`).WillReturnRows(sqlmock.NewRows([]string{"path"}).AddRow(path))
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs(path).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(shared))
		if shared {
			mock.ExpectExec(`UPDATE obsolete_cover_files`).WithArgs(path).WillReturnResult(sqlmock.NewResult(0, 1))
		} else {
			mock.ExpectExec(`DELETE FROM obsolete_cover_files`).WithArgs(path).WillReturnResult(sqlmock.NewResult(0, 1))
		}
		require.NoError(t, m.SweepObsoleteCoverFiles(t.Context()))
		if shared {
			require.FileExists(t, path)
		} else {
			require.NoFileExists(t, path)
		}
	}
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSaveTrackCoverHonorsCanceledLockWait(t *testing.T) {
	m := &CoverManager{}
	m.extractMu.Lock()
	defer m.extractMu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	_, err := m.SaveTrackCover(ctx, &domain.Track{}, "user", nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestBackfillAlbumCoverRestoresThumbnailFromCurrentOriginal(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewCoverManager(t.TempDir(), db, nil)
	original := CoverPath(m.imagesDir, "lib", "track", "original", "jpg")
	thumb := CoverPathWithSuffix(m.imagesDir, "album", "album", "album", "_256", "jpg")
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 400, 400)), nil))
	require.NoError(t, os.MkdirAll(filepath.Dir(original), 0755))
	require.NoError(t, os.WriteFile(original, data.Bytes(), 0600))
	id := "album-cover"
	album := &domain.Album{ID: "album", CoverImageID: &id}
	mock.ExpectQuery(`FROM images WHERE id = \$1`).WithArgs(id).WillReturnRows(
		sqlmock.NewRows([]string{"id", "library_id", "owner_type", "owner_id", "source", "path", "format", "width", "height", "size", "hash", "variants", "created_at", "updated_at", "manually_selected"}).
			AddRow(id, nil, "album", album.ID, "user", original, "jpeg", 400, 400, data.Len(), "hash", `[{"path":"`+thumb+`"}]`, time.Now(), time.Now(), false))
	mock.ExpectExec(`UPDATE images SET format=`).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, m.BackfillAlbumCover(t.Context(), album, false))
	require.FileExists(t, thumb)
	require.Equal(t, id, *album.CoverImageID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFirstNetworkCoverSkipsUnusableCandidates(t *testing.T) {
	var jpegData bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpegData, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil))
	candidates := []port.MetadataCandidate{
		{Source: "first", Score: 1},
		{Source: "first", Score: 0.1, CoverArtURL: "weak-match"},
		{Source: "first", Score: 1, CoverArtURL: "broken"},
		{Source: "second", Score: 0.9, CoverArtURL: "valid"},
		{Source: "third", Score: 1, CoverArtURL: "later"},
	}
	var attempted []string
	data, err := firstNetworkCover(t.Context(), candidates, func(_ context.Context, url string) ([]byte, error) {
		attempted = append(attempted, url)
		if url == "broken" {
			return []byte("invalid image"), nil
		}
		return jpegData.Bytes(), nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"broken", "valid"}, attempted)
	require.Equal(t, jpegData.Bytes(), data)
}

func TestSaveTrackCoverFailedSwitchLeavesOldFiles(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	manager := NewCoverManager(t.TempDir(), db, nil)
	track := &domain.Track{ID: "track", LibraryID: "lib"}
	dir := filepath.Join(manager.imagesDir, track.LibraryID)
	require.NoError(t, os.MkdirAll(dir, 0755))
	old := filepath.Join(dir, "track_track.jpg")
	require.NoError(t, os.WriteFile(old, []byte("old cover"), 0644))
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 100, 100)), nil))

	mock.ExpectQuery(`FROM images WHERE id = \(SELECT cover_image_id`).WithArgs(track.ID).WillReturnRows(
		sqlmock.NewRows([]string{"id", "library_id", "owner_type", "owner_id", "source", "path", "format", "width", "height", "size", "hash", "variants", "created_at", "updated_at", "manually_selected"}).
			AddRow("old", track.LibraryID, "track", track.ID, "embedded", old, "jpeg", 32, 32, 9, "old", "[]", time.Now(), time.Now(), false))
	for _, ext := range []string{"jpg", "png"} {
		mock.ExpectQuery(`FROM images WHERE owner_type = \$1 AND path = \$2`).
			WithArgs("album", filepath.Join(dir, "track_track."+ext)).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	}
	mock.ExpectExec(`INSERT INTO obsolete_cover_files`).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT cover_image_id FROM tracks`).WithArgs(track.ID, track.LibraryID, nil).
		WillReturnRows(sqlmock.NewRows([]string{"cover_image_id"}).AddRow("old"))
	mock.ExpectExec(`UPDATE images SET manually_selected=TRUE`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE tracks SET cover_image_id`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO obsolete_cover_files`).WithArgs(`{"` + old + `"}`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM obsolete_cover_files WHERE path = ANY`).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit().WillReturnError(errors.New("commit failed"))

	_, err = manager.SaveTrackCover(t.Context(), track, "user", data.Bytes())
	require.ErrorContains(t, err, "commit failed")
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	// The failed version is retained for background cleanup, but the old
	// version is never overwritten and remains usable by existing readers.
	require.Len(t, files, 3)
	contents, err := os.ReadFile(old)
	require.NoError(t, err)
	require.Equal(t, "old cover", string(contents))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSaveTrackCoverUpdatesSharedAlbumInPlace(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewCoverManager(t.TempDir(), db, nil)
	track := &domain.Track{ID: "track", LibraryID: "lib"}
	path := CoverPath(m.imagesDir, track.LibraryID, "track", track.ID, "jpg")
	trackThumb := CoverPathWithSuffix(m.imagesDir, track.LibraryID, "track", track.ID, "_64", "jpg")
	albumThumb := CoverPathWithSuffix(m.imagesDir, "album", "album", "album-id", "_256", "jpg")
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 400, 400)), nil))

	mock.ExpectQuery(`FROM images WHERE id = \(SELECT cover_image_id`).WithArgs(track.ID).WillReturnRows(
		sqlmock.NewRows([]string{"id", "library_id", "owner_type", "owner_id", "source", "path", "format", "width", "height", "size", "hash", "variants", "created_at", "updated_at", "manually_selected"}).
			AddRow("track-cover", track.LibraryID, "track", track.ID, "embedded", path, "jpeg", 400, 400, 10, "old", `[{"path":"`+trackThumb+`"}]`, time.Now(), time.Now(), false))
	mock.ExpectQuery(`FROM images WHERE owner_type = \$1 AND path = \$2`).WithArgs("album", path).
		WillReturnRows(sqlmock.NewRows([]string{"id", "library_id", "owner_type", "owner_id", "source", "path", "format", "width", "height", "size", "hash", "variants", "created_at", "updated_at"}).
			AddRow("album-cover", nil, "album", "album-id", "embedded", path, "jpeg", 400, 400, 10, "old", `[{"path":"`+albumThumb+`"}]`, time.Now(), time.Now()))
	mock.ExpectQuery(`FROM images WHERE owner_type = \$1 AND path = \$2`).
		WithArgs("album", CoverPath(m.imagesDir, track.LibraryID, "track", track.ID, "png")).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	var publishedPaths capturedCoverPaths
	mock.ExpectExec(`INSERT INTO obsolete_cover_files`).WithArgs(&publishedPaths).WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT cover_image_id FROM tracks`).WithArgs(track.ID, track.LibraryID, nil).
		WillReturnRows(sqlmock.NewRows([]string{"cover_image_id"}).AddRow("track-cover"))
	mock.ExpectExec(`UPDATE images SET manually_selected=TRUE`).
		WithArgs("user", publishedPaths.originalMatcher(), "jpeg", 400, 400, data.Len(), sqlmock.AnyArg(), sqlmock.AnyArg(), "track-cover", track.ID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE images SET source=`).
		WithArgs("user", publishedPaths.originalMatcher(), "jpeg", 400, 400, data.Len(), sqlmock.AnyArg(), sqlmock.AnyArg(), "album-cover").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE tracks SET cover_image_id`).WithArgs("track-cover", track.ID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO obsolete_cover_files`).WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectExec(`DELETE FROM obsolete_cover_files WHERE path = ANY`).WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectCommit()

	img, err := m.SaveTrackCover(t.Context(), track, "user", data.Bytes())
	require.NoError(t, err)
	require.Equal(t, "track-cover", img.ID)
	require.NotEqual(t, path, img.Path)
	contents, err := os.ReadFile(img.Path)
	require.NoError(t, err)
	require.Equal(t, data.Bytes(), contents)
	require.Len(t, publishedPaths.paths, 3)
	for _, published := range publishedPaths.paths {
		require.FileExists(t, published)
	}
	require.FileExists(t, img.Variants[0].Path)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBackfillAlbumCoverKeepsReplacementThumbnail(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewCoverManager(t.TempDir(), db, nil)
	oldOriginal := CoverPath(m.imagesDir, "lib", "track", "old", "jpg")
	newOriginal := CoverPath(m.imagesDir, "lib", "track", "new", "jpg")
	thumb := CoverPathWithSuffix(m.imagesDir, "album", "album", "album", "_256", "jpg")
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 400, 400)), nil))
	require.NoError(t, os.MkdirAll(filepath.Dir(newOriginal), 0755))
	require.NoError(t, os.WriteFile(newOriginal, data.Bytes(), 0600))
	id := "old-album-cover"
	newTrackCover := "new-track-cover"
	album := &domain.Album{ID: "album", CoverImageID: &id}
	imageColumns := []string{"id", "library_id", "owner_type", "owner_id", "source", "path", "format", "width", "height", "size", "hash", "variants", "created_at", "updated_at", "manually_selected"}
	oldImage := func() *sqlmock.Rows {
		return sqlmock.NewRows(imageColumns).AddRow(id, nil, "album", album.ID, "embedded", oldOriginal, "jpeg", 400, 400, 100, "old-hash", `[{"path":"`+thumb+`"}]`, time.Now(), time.Now(), false)
	}
	mock.ExpectQuery(`FROM images WHERE id = \$1`).WithArgs(id).WillReturnRows(oldImage())
	mock.ExpectQuery(`WHERE ta.album_id = \$1`).WithArgs(album.ID).WillReturnRows(sqlmock.NewRows([]string{
		"id", "library_id", "title", "cover_image_id", "duration", "bit_rate", "sample_rate", "channels", "file_path", "file_size", "file_format", "audio_codec", "external_id", "metadata_source", "external_ids", "acoust_id", "hash", "lyrics_mask", "lyrics_offset", "heat", "play_count", "last_played_at", "metadata", "version", "version_label", "created_at", "updated_at", "title_source",
	}).AddRow("new", "lib", "Song", newTrackCover, 1, 0, 0, 0, "/music/song.mp3", 1, "mp3", "mp3", "", "musicbrainz", "{}", "", "", 0, 0, 0, 0, nil, nil, 1, "", time.Now(), time.Now(), ""))
	mock.ExpectQuery(`FROM images WHERE id = \$1`).WithArgs(newTrackCover).WillReturnRows(
		sqlmock.NewRows(imageColumns).AddRow(newTrackCover, "lib", "track", "new", "embedded", newOriginal, "jpeg", 400, 400, data.Len(), "new-hash", "[]", time.Now(), time.Now(), false))
	mock.ExpectQuery(`FROM images WHERE id = \$1`).WithArgs(id).WillReturnRows(oldImage())
	mock.ExpectExec(`INSERT INTO images`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE albums SET`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT DISTINCT path FROM images .* jsonb_array_elements`).
		WithArgs(pq.Array([]string{oldOriginal, thumb}), pq.Array([]string{id})).
		WillReturnRows(sqlmock.NewRows([]string{"path"}).AddRow(thumb))
	mock.ExpectExec(`DELETE FROM images WHERE id = \$1`).WithArgs(id).WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, m.BackfillAlbumCover(t.Context(), album, false))
	require.NotEqual(t, id, *album.CoverImageID)
	require.FileExists(t, thumb)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBackfillScannedAlbumCoverSkipsUnlinkedOrAlreadyCoveredAlbum(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			m := NewCoverManager(t.TempDir(), db, nil)
			rows := sqlmock.NewRows([]string{
				"id", "title", "artist_id", "external_id", "metadata_source", "external_ids", "country", "year", "genre", "cover_image_id", "song_count", "duration", "created_at", "updated_at",
			})
			if linked {
				rows.AddRow("album", "Album", "artist", "", "user", "{}", "", 0, "", "saved-cover", 1, 0, time.Now(), time.Now())
			}
			mock.ExpectQuery(`FROM albums al JOIN track_albums ta ON ta.album_id = al.id`).
				WithArgs("track", "album").WillReturnRows(rows)
			require.NoError(t, m.BackfillScannedAlbumCover(t.Context(), "track", "album"))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestScannedAlbumCoverPublishesOnlyForCommittedLink(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			m := NewCoverManager(t.TempDir(), db, nil)
			original := CoverPath(m.imagesDir, "other-library", "track", "donor", "jpg")
			thumb := CoverPathWithSuffix(m.imagesDir, "album", "album", "album", "_256", "jpg")
			var data bytes.Buffer
			require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 400, 400)), nil))
			require.NoError(t, os.MkdirAll(filepath.Dir(original), 0755))
			require.NoError(t, os.WriteFile(original, data.Bytes(), 0600))
			mock.ExpectQuery(`FROM albums al JOIN track_albums ta`).WithArgs("scanned-track", "album").
				WillReturnRows(sqlmock.NewRows([]string{
					"id", "title", "artist_id", "external_id", "metadata_source", "external_ids", "country", "year", "genre", "cover_image_id", "song_count", "duration", "created_at", "updated_at",
				}).AddRow("album", "Album", "artist", "", "user", "{}", "", 0, "", nil, 2, 0, time.Now(), time.Now()))
			mock.ExpectQuery(`WHERE ta.album_id = \$1`).WithArgs("album").WillReturnRows(sqlmock.NewRows([]string{
				"id", "library_id", "title", "cover_image_id", "duration", "bit_rate", "sample_rate", "channels", "file_path", "file_size", "file_format", "audio_codec", "external_id", "metadata_source", "external_ids", "acoust_id", "hash", "lyrics_mask", "lyrics_offset", "heat", "play_count", "last_played_at", "metadata", "version", "version_label", "created_at", "updated_at", "title_source",
			}).AddRow("donor", "other-library", "Song", "donor-cover", 1, 0, 0, 0, "/music/song.mp3", 1, "mp3", "mp3", "", "musicbrainz", "{}", "", "", 0, 0, 0, 0, nil, nil, 1, "", time.Now(), time.Now(), ""))
			mock.ExpectQuery(`FROM images WHERE id = \$1`).WithArgs("donor-cover").WillReturnRows(sqlmock.NewRows([]string{
				"id", "library_id", "owner_type", "owner_id", "source", "path", "format", "width", "height", "size", "hash", "variants", "created_at", "updated_at", "manually_selected",
			}).AddRow("donor-cover", "other-library", "track", "donor", "embedded", original, "jpeg", 400, 400, data.Len(), "hash", "[]", time.Now(), time.Now(), false))
			mock.ExpectBegin()
			mock.ExpectQuery(`SELECT id FROM albums .* FOR NO KEY UPDATE`).WithArgs(pq.Array([]string{"album"})).
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("album"))
			mock.ExpectQuery(`SELECT EXISTS .*FROM albums al JOIN track_albums`).WithArgs("scanned-track", "album").
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(linked))
			if linked {
				mock.ExpectExec(`INSERT INTO images`).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectExec(`UPDATE albums SET cover_image_id`).WithArgs("scanned-track", "album", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			} else {
				mock.ExpectRollback()
			}

			require.NoError(t, m.BackfillScannedAlbumCover(t.Context(), "scanned-track", "album"))
			require.FileExists(t, original)
			if linked {
				require.FileExists(t, thumb)
			} else {
				entries, err := os.ReadDir(filepath.Dir(thumb))
				require.NoError(t, err)
				require.Empty(t, entries, "rejected publication must leave no album thumbnail or staged file")
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
