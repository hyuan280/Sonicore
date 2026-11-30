package metadata

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/port"
)

const (
	MaxCoverUploadBytes = 20 << 20
	MaxCoverDimension   = 5000
)

var ErrInvalidCover = errors.New("invalid cover image")
var ErrStaleCoverPreview = errors.New("cover preview no longer matches track metadata")

// PrepareCover validates untrusted image data before normalizing it to JPEG.
func PrepareCover(data []byte) ([]byte, error) {
	return prepareCover(context.Background(), data)
}

func prepareCover(ctx context.Context, data []byte) ([]byte, error) {
	if len(data) > MaxCoverUploadBytes {
		return nil, ErrCoverTooLarge
	}
	if len(data) == 0 {
		return nil, ErrInvalidCover
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return nil, ErrInvalidCover
	}
	if cfg.Width > MaxCoverDimension || cfg.Height > MaxCoverDimension {
		return nil, ErrCoverTooLarge
	}
	if format == "jpeg" {
		if err := coverPixels.LockContext(ctx); err != nil {
			return nil, err
		}
		defer coverPixels.Unlock()
		return prepareJPEGCover(data)
	}
	jpeg, err := encodeCoverJPEG(ctx, data)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrInvalidCover
	}
	return jpeg, nil
}

func (m *CoverManager) PreviewTrackCover(ctx context.Context, track *domain.Track, source string) ([]byte, error) {
	if source == "embedded" {
		data, _, err := m.extractor.extractAttachedCover(ctx, track.FilePath)
		if err != nil {
			return nil, err
		}
		return prepareCover(ctx, data)
	}
	if source != "network" {
		return nil, ErrNoCover
	}
	return m.findNetworkCover(ctx, networkCoverQuery(track))
}

func networkCoverQuery(track *domain.Track) port.MetadataQuery {
	var album *domain.Album
	if len(track.Albums) > 0 && track.Albums[0] != nil {
		album = track.Albums[0].Album
	}
	return trackCoverQuery(track, album)
}

func NetworkCoverFingerprint(track *domain.Track) string {
	data, _ := json.Marshal(struct {
		Query              port.MetadataQuery
		Source, ExternalID string
	}{networkCoverQuery(track), track.MetadataSource, track.ExternalID})
	return contentHash(data)
}

func (m *CoverManager) HasNetworkCoverSource() bool {
	if m.newRegistry == nil {
		return false
	}
	for _, provider := range m.newRegistry().Sources() {
		if provider.Capabilities()&port.FieldCoverURL != 0 {
			return true
		}
	}
	return false
}

func isEditedTrackCover(img *domain.Image) bool {
	return img.OwnerType == "track" && (img.ManuallySelected || filepath.Base(img.Path) == "edit_"+img.ID+".jpg")
}

// Restore only recorded variants; a missing manual original cannot be
// recovered by substituting embedded or network artwork.
func restoreTrackCoverVariants(ctx context.Context, img *domain.Image) error {
	for _, variant := range img.Variants {
		if variant.Path == img.Path || CoverFileExists(variant.Path) {
			continue
		}
		data, err := os.ReadFile(img.Path)
		if err != nil {
			return err
		}
		var files coverReplacement
		defer files.clean()
		if jpegOrientation(data) != 1 {
			data, err = prepareCover(ctx, data)
			if err != nil {
				return err
			}
		}
		if err := files.stage(variant.Path, func(tmp string) error {
			if err := resizeCoverThumbnail(ctx, data, tmp, 64); err != nil {
				return err
			}
			if fileSize(tmp) == 0 {
				return ErrInvalidCover
			}
			return nil
		}); err != nil {
			return err
		}
		if err := files.publish(); err != nil {
			return errors.Join(err, files.restore())
		}
	}
	return nil
}

// SaveTrackCover publishes prepared JPEG data. A failed write or transaction
// leaves the previous pointer and files untouched.
func (m *CoverManager) SaveTrackCover(ctx context.Context, track *domain.Track, source string, data []byte) (*domain.Image, error) {
	return m.SaveTrackCoverPreview(ctx, track, source, data, "")
}

func (m *CoverManager) SaveTrackCoverPreview(ctx context.Context, track *domain.Track, source string, data []byte, fingerprint string) (*domain.Image, error) {
	if err := m.extractMu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer m.extractMu.Unlock()
	var expectedTrackUpdate *time.Time
	if fingerprint != "" {
		current, err := m.tracks.FindByID(ctx, track.ID)
		if err != nil {
			return nil, err
		}
		if NetworkCoverFingerprint(current) != fingerprint {
			return nil, ErrStaleCoverPreview
		}
		expectedTrackUpdate = &current.UpdatedAt
	}
	old, err := m.images.FindTrackCover(ctx, track.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	dir := filepath.Join(m.imagesDir, track.LibraryID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	version := "_" + domain.NewID()
	path := CoverPathWithSuffix(m.imagesDir, track.LibraryID, "track", track.ID, version, "jpg")
	thumb := CoverPathWithSuffix(m.imagesDir, track.LibraryID, "track", track.ID, version+"_64", "jpg")
	var files coverReplacement
	defer files.clean()
	if err := files.stage(path, func(tmp string) error { return os.WriteFile(tmp, data, 0644) }); err != nil {
		return nil, err
	}
	format, width, height, hash := imageInfo(data)
	now := time.Now()
	img := &domain.Image{
		ID: domain.NewID(), LibraryID: track.LibraryID, OwnerType: "track", OwnerID: track.ID, ManuallySelected: true,
		Source: source, Path: path, Format: format, Width: width, Height: height,
		Size: int64(len(data)), Hash: hash, CreatedAt: now, UpdatedAt: now,
	}
	if err := files.stageVariant(ctx, img, data, thumb, 64); err != nil {
		return nil, err
	}
	// Previous manual saves used a separate path. Include it and the old PNG
	// name so any albums that still share a legacy original follow the update.
	paths := []string{CoverPath(m.imagesDir, track.LibraryID, "track", track.ID, "jpg"), CoverPath(m.imagesDir, track.LibraryID, "track", track.ID, "png")}
	if old != nil && !slices.Contains(paths, old.Path) {
		paths = append(paths, old.Path)
	}
	var albums, previousAlbums []domain.Image
	for _, oldPath := range paths {
		refs, err := m.images.FindByPath(ctx, "album", oldPath)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			previousAlbums = append(previousAlbums, ref)
			ref.Source, ref.Path, ref.Format = source, path, format
			ref.Width, ref.Height, ref.Size, ref.Hash = width, height, img.Size, hash
			albumThumb := CoverPathWithSuffix(m.imagesDir, "album", "album", ref.OwnerID, version+"_256", "jpg")
			if err := files.stageVariant(ctx, &ref, data, albumThumb, 256); err != nil {
				return nil, err
			}
			albums = append(albums, ref)
		}
	}
	if old != nil {
		previousAlbums = append(previousAlbums, *old)
	}
	var obsolete []string
	for _, previous := range previousAlbums {
		if previous.Path != "" && files[previous.Path] == nil {
			obsolete = append(obsolete, previous.Path)
		}
		for _, variant := range previous.Variants {
			if variant.Path != "" && files[variant.Path] == nil {
				obsolete = append(obsolete, variant.Path)
			}
		}
	}
	published := make([]string, 0, len(files))
	for path := range files {
		published = append(published, path)
	}
	if err := m.images.QueueCoverFileCleanup(ctx, published); err != nil {
		return nil, err
	}
	for _, entry := range files {
		// Link fails if the destination exists; published bytes never replace
		// files that a reader may already have resolved through the database.
		if err := os.Link(entry.staged, entry.path); err != nil {
			return nil, err
		}
	}
	dirs := make(map[string]struct{})
	for _, path := range published {
		dirs[filepath.Dir(path)] = struct{}{}
	}
	// Also persist directory entries for newly created library/album folders.
	dirs[m.imagesDir] = struct{}{}
	for dir := range dirs {
		if err := syncCoverPath(dir); err != nil {
			return nil, err
		}
	}
	if err := m.images.SaveSelectedTrackCover(ctx, img, albums, obsolete, published, expectedTrackUpdate); err != nil {
		if expectedTrackUpdate != nil && errors.Is(err, sql.ErrNoRows) {
			return nil, ErrStaleCoverPreview
		}
		return nil, err
	}
	m.clearFail(track.ID)
	return img, nil
}

type coverReplacementFile struct {
	path, staged, backup string
	published            bool
}

type coverReplacement map[string]*coverReplacementFile

func (r *coverReplacement) stage(path string, write func(string) error) error {
	if *r == nil {
		*r = make(coverReplacement)
	}
	if (*r)[path] != nil {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".cover-stage-*")
	if err != nil {
		return err
	}
	entry := &coverReplacementFile{path: path, staged: f.Name()}
	(*r)[path] = entry
	if err := f.Close(); err != nil {
		return err
	}
	if err := write(entry.staged); err != nil {
		return err
	}
	if err := os.Chmod(entry.staged, 0644); err != nil {
		return err
	}
	return syncCoverPath(entry.staged)
}

func syncCoverPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (r *coverReplacement) stageVariant(ctx context.Context, img *domain.Image, data []byte, thumb string, size int) error {
	variant := domain.ImageVariant{Path: img.Path, Width: img.Width, Height: img.Height, Size: img.Size}
	if img.Width > size || img.Height > size {
		if err := r.stage(thumb, func(tmp string) error { return resizeCoverThumbnail(ctx, data, tmp, size) }); err != nil {
			return err
		}
		w, h := scaledDims(img.Width, img.Height, size)
		variant = domain.ImageVariant{Path: thumb, Width: w, Height: h, Size: fileSize((*r)[thumb].staged)}
	}
	img.Variants = domain.ImageVariants{variant}
	return nil
}

func (r coverReplacement) publish() error {
	for _, f := range r {
		if err := os.Link(f.path, f.staged+".bak"); err == nil {
			f.backup = f.staged + ".bak"
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(f.staged, f.path); err != nil {
			return err
		}
		f.published = true
	}
	return nil
}

func (r coverReplacement) restore() error {
	var restoreErr error
	for _, f := range r {
		if !f.published {
			continue
		}
		if f.backup != "" {
			if err := os.Rename(f.backup, f.path); err != nil {
				restoreErr = errors.Join(restoreErr, err)
				f.backup = "" // Leave the backup on disk for recovery.
			}
		} else if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			restoreErr = errors.Join(restoreErr, err)
		}
	}
	return restoreErr
}

func (r *coverReplacement) clean() {
	for _, f := range *r {
		os.Remove(f.staged)
		if f.backup != "" {
			os.Remove(f.backup)
		}
	}
}

func (m *CoverManager) removeUnusedCoverFiles(ctx context.Context, img *domain.Image, excludedIDs ...string) error {
	var paths []string
	if img.Path != "" {
		paths = append(paths, img.Path)
	}
	for _, variant := range img.Variants {
		paths = append(paths, variant.Path)
	}
	shared, err := m.images.SharedPaths(ctx, paths, excludedIDs)
	if err != nil {
		return err
	}
	return m.removeOrphanCoverFiles(ctx, *img, shared)
}

// ClearAutomaticTrackCover invalidates scanner output after re-identification
// without clearing a cover explicitly selected by a user.
func (m *CoverManager) ClearAutomaticTrackCover(ctx context.Context, track *domain.Track) error {
	m.extractMu.Lock()
	defer m.extractMu.Unlock()
	img, err := m.images.FindTrackCover(ctx, track.ID)
	if errors.Is(err, sql.ErrNoRows) {
		track.CoverImageID = nil
		return nil
	}
	if err != nil {
		return err
	}
	if isEditedTrackCover(img) {
		track.CoverImageID = &img.ID
		return nil
	}
	if err := m.deleteTrackCoversLocked(ctx, track.LibraryID, track.ID, img); err != nil {
		return err
	}
	track.CoverImageID = nil
	return nil
}

// ReadCoverUpload caps the raw upload before decoding it.
func ReadCoverUpload(r io.Reader) ([]byte, error) {
	return ReadCoverUploadContext(context.Background(), r)
}

func ReadCoverUploadContext(ctx context.Context, r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxCoverUploadBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxCoverUploadBytes {
		return nil, ErrCoverTooLarge
	}
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png" && format != "webp") {
		return nil, ErrInvalidCover
	}
	return prepareCover(ctx, data)
}

// DeleteMissingTrack serializes track deletion with cover saves and imports.
func (m *CoverManager) DeleteMissingTrack(ctx context.Context, trackID string) error {
	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	defer m.extractMu.Unlock()
	deleteCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return m.tracks.DeleteWithCoverCleanup(deleteCtx, trackID)
}

// SweepObsoleteCoverFiles retries cleanup recorded by committed edits and deletions.
func (m *CoverManager) SweepObsoleteCoverFiles(ctx context.Context) error {
	paths, err := m.images.ObsoleteCoverFiles(ctx)
	if err != nil {
		return err
	}
	var sweepErr error
	for _, path := range paths {
		if err := m.extractMu.LockContext(ctx); err != nil {
			return errors.Join(sweepErr, err)
		}
		fileCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := m.cleanObsoleteCoverFile(fileCtx, path)
		cancel()
		m.extractMu.Unlock()
		sweepErr = errors.Join(sweepErr, err)
	}
	return sweepErr
}

func (m *CoverManager) cleanObsoleteCoverFile(ctx context.Context, path string) error {
	referenced, err := m.images.CoverFileReferenced(ctx, path)
	if err == nil && !referenced {
		err = os.Remove(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return m.images.FinishCoverFileCleanup(ctx, path)
		}
	}
	return errors.Join(err, m.images.DeferCoverFileCleanup(ctx, path))
}

// Staging files are short lived, even when their final links await cleanup.
func (m *CoverManager) SweepCoverStagingFiles(ctx context.Context) error {
	cutoff := time.Now().Add(-time.Hour)
	return filepath.WalkDir(m.imagesDir, func(path string, entry os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), ".cover-stage-") {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
			if err := m.extractMu.LockContext(ctx); err != nil {
				return err
			}
			err := os.Remove(path)
			m.extractMu.Unlock()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	})
}
