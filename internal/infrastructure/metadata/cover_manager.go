package metadata

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/port"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/repository"
	"github.com/sonicore/server/internal/infrastructure/ssrf"
)

// CoverManager owns the cover-image lifecycle: extraction of embedded cover
// art to disk, the images-table rows (original + variants), and cleanup.
//
// Layout conventions:
//   - track originals: {images}/{library}/track_{id}.jpg
//   - track thumbnails: {images}/{library}/track_{id}_64.jpg
//   - album originals reference a track's original path (no copy)
//   - album thumbnails: {images}/album/album_{id}_256.jpg
//
// The 64/256 variant is only produced when the source is larger than the
// target; otherwise the variant references the original path, so a missing
// thumbnail file is a normal state, not a missing cover.
type CoverManager struct {
	imagesDir string
	extractor *CoverExtractor
	images    *repository.ImageRepo
	albums    *repository.AlbumRepo
	tracks    *repository.TrackRepo
	artists   *repository.ArtistRepo

	// newRegistry builds the current metadata source chain (settings-aware)
	// when the embedded cover is missing and a platform cover should be
	// looked up through the track's source. Nil disables network covers.
	newRegistry func() *Registry

	// extractMu serializes re-extraction so concurrent cover requests for
	// the same missing file cannot race on file writes and row replacement.
	extractMu coverLock

	// recentFails memoizes failed extractions (keyed by track/album id) so a
	// broken track (e.g. its audio file was deleted) is not re-attempted by
	// spawning ffmpeg on every cover request.
	recentFails map[string]time.Time
	failMu      sync.Mutex
}

const coverFailCooldown = 60 * time.Second

type coverLock struct {
	once sync.Once
	gate chan struct{}
}

func (l *coverLock) LockContext(ctx context.Context) error {
	l.once.Do(func() { l.gate = make(chan struct{}, 1) })
	select {
	case l.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			l.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *coverLock) Lock()   { _ = l.LockContext(context.Background()) }
func (l *coverLock) Unlock() { <-l.gate }

// maxNetworkCoverBytes caps downloaded cover payloads (e.g. NetEase picUrl)
// so a hostile or misconfigured upstream cannot exhaust memory.
const maxNetworkCoverBytes = 20 << 20

// maxCoverDimension caps the pixel size of downloaded covers (checked via
// the image header before a full decode) so a small payload that declares a
// huge canvas cannot blow up memory during decode/resize.
const maxCoverDimension = 5000

// maxCoverCandidateAttempts bounds how many platform cover candidates are
// downloaded before giving up (each fetch can take up to 30s), so a slow or
// hung CDN cannot stall the whole scan for minutes.
const maxCoverCandidateAttempts = 2

// vettedHTTPClient is the shared client for downloaded covers. Reusing one
// Transport (instead of a fresh one per fetch) avoids leaking an idle
// connection + readLoop/writeLoop goroutine per download: a transport whose
// IdleConnTimeout is zero never reaps idle connections, and nothing here
// calls CloseIdleConnections.
var vettedHTTPClient = sync.OnceValue(func() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			// Proxy is disabled so the pinned dialer always connects to the
			// target host directly (an HTTP(S)_PROXY env var would otherwise
			// route the connection away from the validated address).
			Proxy:           nil,
			DialContext:     ssrf.PublicDialContext(dialer),
			IdleConnTimeout: 90 * time.Second,
		},
		CheckRedirect: redirectGuard,
	}
})

func vettedClient() *http.Client { return vettedHTTPClient() }

// redirectGuard constrains cover redirects: a bounded hop count, no https→http
// downgrade from the original request, and every hop host re-vetted.
func redirectGuard(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("https→http redirect downgrade blocked")
	}
	if !ssrf.SafeURLCtx(req.Context(), req.URL.String()) {
		return errors.New("redirect to disallowed cover host")
	}
	return nil
}

// fetchImage downloads a cover image and validates that the payload decodes
// as an image. A 30s timeout bounds a hung upstream; request cancellation is
// propagated through the context. The URL is validated (scheme + host) and
// connections are pinned to public addresses at dial time, so a compromised
// upstream cannot pivot the server into internal services.
func fetchImage(ctx context.Context, url string) ([]byte, error) {
	if !ssrf.SafeURLCtx(ctx, url) {
		return nil, fmt.Errorf("cover request: rejected URL %q", url)
	}
	return fetchImageWithClient(ctx, url, vettedClient())
}

// fetchImageUnchecked downloads and validates an image payload without the
// SSRF host guard (tests use loopback servers). Callers must have already
// vetted the URL via safeCoverURL.
func fetchImageUnchecked(ctx context.Context, url string) ([]byte, error) {
	return fetchImageWithClient(ctx, url, nil)
}

// fetchImageWithClient performs the shared download pipeline (redirect guard,
// size cap, dimension cap, decode validation) with the given client; a nil
// client uses a plain loopback-friendly one.
func fetchImageWithClient(ctx context.Context, url string, client *http.Client) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("cover request: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36")
	if client == nil {
		client = &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: redirectGuard,
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cover download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cover download: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxNetworkCoverBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cover read: %w", err)
	}
	if len(data) > maxNetworkCoverBytes {
		return nil, fmt.Errorf("cover download: %w", ErrCoverTooLarge)
	}
	// Check the canvas size from the header before a full decode so a tiny
	// payload declaring a huge image cannot exhaust memory.
	cfg, format, cerr := image.DecodeConfig(bytes.NewReader(data))
	if cerr != nil {
		return nil, fmt.Errorf("cover download: %w: not a decodable image: %v", ErrInvalidCover, cerr)
	} else if cfg.Width > maxCoverDimension || cfg.Height > maxCoverDimension {
		return nil, fmt.Errorf("cover download: %w: image %dx%d exceeds %dpx limit", ErrCoverTooLarge, cfg.Width, cfg.Height, maxCoverDimension)
	}
	// Full-decode validate only JPEG payloads: non-JPEG covers are re-encoded
	// by ensureJPEG right after this, which full-decodes them anyway, so a
	// second decode here would double the peak memory of large covers.
	if format == "jpeg" {
		if err := coverPixels.LockContext(ctx); err != nil {
			return nil, err
		}
		defer coverPixels.Unlock()
		if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
			return nil, fmt.Errorf("cover download: %w: not a decodable image: %v", ErrInvalidCover, err)
		}
	}
	return data, nil
}

// safeCoverURL reports whether a cover URL is acceptable: http/https only,
// with a host resolving to public addresses (no loopback, private, link-local
// or unspecified IPs) — so a malicious picUrl cannot pivot the server into
// internal services (cloud metadata 169.254.169.254, management ports, ...).
// The check is a cheap pre-filter; the vetted dialer re-resolves and pins at
// connect time to close the DNS-rebinding window.
func safeCoverURL(raw string) bool {
	return ssrf.SafeURL(raw)
}

func NewCoverManager(imagesDir string, db *sql.DB, newRegistry func() *Registry) *CoverManager {
	return &CoverManager{
		imagesDir:   imagesDir,
		extractor:   NewCoverExtractor(imagesDir),
		images:      repository.NewImageRepo(db),
		albums:      repository.NewAlbumRepo(db),
		tracks:      repository.NewTrackRepo(db),
		artists:     repository.NewArtistRepo(db),
		newRegistry: newRegistry,
		recentFails: make(map[string]time.Time),
	}
}

func (m *CoverManager) recentFail(key string) bool {
	m.failMu.Lock()
	defer m.failMu.Unlock()
	if t, ok := m.recentFails[key]; ok && time.Since(t) < coverFailCooldown {
		return true
	}
	return false
}

func (m *CoverManager) noteFail(key string) {
	m.failMu.Lock()
	defer m.failMu.Unlock()
	// Opportunistically purge expired entries so the map stays bounded over
	// the server's lifetime.
	for k, t := range m.recentFails {
		if time.Since(t) >= coverFailCooldown {
			delete(m.recentFails, k)
		}
	}
	m.recentFails[key] = time.Now()
}

func (m *CoverManager) clearFail(key string) {
	m.failMu.Lock()
	defer m.failMu.Unlock()
	delete(m.recentFails, key)
}

// TrackCoverComplete reports whether the track's cover is present. In
// non-overwrite mode the DB pointer alone is authoritative; in overwrite
// mode the stored automatic original must also exist on disk. A manually
// selected cover is left alone even if its original is missing.
func (m *CoverManager) TrackCoverComplete(ctx context.Context, track *domain.Track, overwrite bool) bool {
	if track == nil || track.CoverImageID == nil {
		return false
	}
	if !overwrite {
		return true
	}
	img, err := m.images.FindByID(ctx, *track.CoverImageID)
	if err != nil {
		return false
	}
	if isEditedTrackCover(img) {
		return true
	}
	return CoverFileExists(img.Path)
}

// AlbumCoverComplete mirrors TrackCoverComplete for albums.
func (m *CoverManager) AlbumCoverComplete(ctx context.Context, album *domain.Album, overwrite bool) bool {
	if album == nil || album.CoverImageID == nil {
		return false
	}
	if !overwrite {
		return true
	}
	img, err := m.images.FindByID(ctx, *album.CoverImageID)
	if err != nil {
		return false
	}
	return CoverFileExists(img.Path)
}

// ExtractTrackCover extracts the embedded cover of a track, writes the
// original (and 64px thumbnail when the source is larger), records the
// images row, persists the track, and backfills the album cover from this
// track when the album has none.
//
// Files are written under temporary names and renamed only after the new
// images row exists, so a failure at any step leaves the previous row and
// files intact.
func (m *CoverManager) ExtractTrackCover(ctx context.Context, libraryID string, track *domain.Track, album *domain.Album, force bool) error {
	m.extractMu.Lock()
	defer m.extractMu.Unlock()

	// The failure memo only applies to on-demand HTTP restores; scans pass
	// force=true so a previously failing track is retried.
	if !force && m.recentFail(track.ID) {
		return fmt.Errorf("cover extraction recently failed for %s", track.ID)
	}
	// Concurrent requests for the same missing cover serialize on the lock;
	// if a previous request already restored every file (original and
	// variants), nothing to do.
	if !force && track.CoverImageID != nil {
		if img, err := m.images.FindByID(ctx, *track.CoverImageID); err == nil && (isEditedTrackCover(img) || imageFilesIntact(img)) {
			return nil
		}
	}

	data, _, err := m.extractor.ExtractFromFile(ctx, track.FilePath)
	if err != nil {
		m.noteFail(track.ID)
		return err
	}
	// Originals are stored as JPEG regardless of the embedded format.
	data, err = encodeCoverJPEG(ctx, data)
	if err != nil {
		m.noteFail(track.ID)
		return err
	}
	return m.importTrackCoverLocked(ctx, libraryID, track, album, data, "embedded")
}

// EnsureTrackCover makes sure the track has a cover, following the unified
// flow used by scans and on-demand HTTP restores: the embedded cover is
// extracted first; when the file carries none and searchPlatform is true,
// the platform chain is asked for the track (the query is built from its own
// title/album, so the source recorded in metadata_source re-provides the
// cover) and the hit's cover is downloaded and imported with the "network"
// source. Both paths land in the same hash-split / atomic-commit pipeline.
//
// force bypasses the failure memo and the intact re-check (scans); false
// applies them (HTTP requests). searchPlatform enables the platform lookup:
// callers that already ran the recognition chain and got no match pass
// false so the search is not repeated (scanner/reidentify); on-demand HTTP
// restores pass true (no recognition context available). Failures of either
// stage are memoized for the cooldown window.
func (m *CoverManager) EnsureTrackCover(ctx context.Context, libraryID string, track *domain.Track, album *domain.Album, force, searchPlatform bool) error {
	return m.ensureTrackCover(ctx, libraryID, track, album, force, searchPlatform, true)
}

// EnsureScannedTrackCover uses the album for search context only. The scanner
// backfills the album separately from its committed members.
func (m *CoverManager) EnsureScannedTrackCover(ctx context.Context, libraryID string, track *domain.Track, album *domain.Album, searchPlatform bool) error {
	return m.ensureTrackCover(ctx, libraryID, track, album, true, searchPlatform, false)
}

func (m *CoverManager) ensureTrackCover(ctx context.Context, libraryID string, track *domain.Track, album *domain.Album, force, searchPlatform, backfillAlbum bool) error {
	var albumToBackfill *domain.Album
	if backfillAlbum {
		albumToBackfill = album
	}
	// ---- Embedded extraction runs under the lock (short critical section) ----
	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	current, err := m.currentImportCover(ctx, track)
	if err != nil {
		m.extractMu.Unlock()
		return err
	}
	if current != nil && isEditedTrackCover(current) {
		defer m.extractMu.Unlock()
		if force && !CoverFileExists(current.Path) {
			return nil
		}
		return restoreTrackCoverVariants(ctx, current)
	}
	if !force && m.recentFail(track.ID) {
		m.extractMu.Unlock()
		return fmt.Errorf("cover extraction recently failed for %s", track.ID)
	}
	// Concurrent requests for the same missing cover serialize on the lock;
	// if a previous request already restored every file (original and
	// variants), nothing to do.
	if !force && current != nil && imageFilesIntact(current) {
		m.extractMu.Unlock()
		return nil
	}

	data, _, err := m.extractor.ExtractFromFile(ctx, track.FilePath)
	if err == nil {
		data, err = encodeCoverJPEG(ctx, data)
		if err == nil {
			err = m.importTrackCoverLocked(ctx, libraryID, track, albumToBackfill, data, "embedded")
			if err == nil {
				m.clearFail(track.ID)
				m.extractMu.Unlock()
				return nil
			}
		}
	}
	m.extractMu.Unlock()

	// ---- Platform cover lookup + download runs OUTSIDE the lock so a slow
	// or hung upstream/DNS cannot serialize every cover operation globally. ----
	var platformErr error
	var networkData []byte
	if searchPlatform && m.newRegistry != nil && track.Title != "" {
		networkData, platformErr = m.findNetworkCover(ctx, trackCoverQuery(track, album))
		if errors.Is(platformErr, ErrNoCover) {
			platformErr = nil
		} else if platformErr != nil {
			logger.Error("[cover] platform lookup error for %s: %v", track.ID, platformErr)
		}
	}

	// ---- Re-acquire the lock; a concurrent request may have restored the
	// cover while we were downloading. Query the CURRENT database state by
	// owner: the caller's track pointer is a stale snapshot and cannot see a
	// cover a concurrent request imported during the download window.
	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	defer m.extractMu.Unlock()
	current, checkErr := m.currentImportCover(ctx, track)
	if checkErr != nil {
		return checkErr
	}
	if current != nil && isEditedTrackCover(current) {
		return nil
	}
	if !force && current != nil && imageFilesIntact(current) {
		return nil
	}
	if networkData != nil {
		if ierr := m.importTrackCoverLocked(ctx, libraryID, track, albumToBackfill, networkData, "network"); ierr == nil {
			m.clearFail(track.ID)
			return nil
		} else {
			err = ierr
		}
	}

	// Surface the platform failure alongside whatever embedded-extraction
	// error we already carry so callers can distinguish a source outage from
	// a genuinely coverless track.
	if err == nil {
		if platformErr != nil {
			err = fmt.Errorf("no embedded cover and platform lookup failed for %s: %w", track.ID, platformErr)
		} else {
			err = fmt.Errorf("no embedded cover and no platform cover for %s", track.ID)
		}
	} else if platformErr != nil {
		// %w keeps the embedded-extraction error in the chain so callers can
		// still inspect the original root cause (e.g. a genuinely coverless
		// file vs an upstream fault) via errors.Is/errors.As.
		err = fmt.Errorf("%w; platform lookup failed: %w", err, platformErr)
	}
	m.noteFail(track.ID)
	return err
}

func trackCoverQuery(track *domain.Track, album *domain.Album) port.MetadataQuery {
	query := port.MetadataQuery{Title: track.Title}
	for _, artist := range track.Artists {
		if artist != nil && artist.Artist != nil && artist.Role == "performer" && artist.Artist.Name != "" {
			query.Artist = artist.Artist.Name
			break
		}
	}
	if query.Artist == "" && track.Artist != nil {
		query.Artist = track.Artist.Name
	}
	if query.Artist == domain.UnknownArtistName {
		query.Artist = ""
	}
	if album != nil {
		query.Album = album.Title
	}
	return query
}

// findNetworkCover is the network fallback shared by scans and manual previews.
func (m *CoverManager) findNetworkCover(ctx context.Context, query port.MetadataQuery) ([]byte, error) {
	if m.newRegistry == nil || query.Title == "" {
		return nil, ErrNoCover
	}
	var candidates []port.MetadataCandidate
	var searchErr error
	for _, source := range m.newRegistry().Sources() {
		if source.Capabilities()&port.FieldCoverURL == 0 {
			continue
		}
		matches, err := source.SearchCandidates(ctx, query)
		if err != nil {
			searchErr = err
			continue
		}
		candidates = append(candidates, matches...)
	}
	data, err := firstNetworkCover(ctx, candidates, fetchImage)
	if errors.Is(err, ErrNoCover) && searchErr != nil {
		return nil, searchErr
	}
	return data, err
}

func firstNetworkCover(ctx context.Context, candidates []port.MetadataCandidate, download func(context.Context, string) ([]byte, error)) ([]byte, error) {
	lastErr := ErrNoCover
	attempts := 0
	for _, candidate := range candidates {
		if candidate.CoverArtURL == "" || candidate.Score < identifyThreshold {
			continue
		}
		if attempts >= maxCoverCandidateAttempts {
			break
		}
		attempts++
		data, err := download(ctx, candidate.CoverArtURL)
		if err == nil {
			if jpegOrientation(data) != 1 {
				data, err = prepareCover(ctx, data)
			} else {
				data, err = encodeCoverJPEG(ctx, data)
			}
			if err == nil {
				return data, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			err = fmt.Errorf("cover conversion: %w: %v", ErrInvalidCover, err)
		}
		lastErr = err
	}
	return nil, lastErr
}

// ImportTrackCoverURL downloads a cover from a platform-provided URL and
// imports it as the track's cover with the "network" source, through the
// same hash-split / atomic-commit pipeline as embedded extraction. Used by
// the scanner to reuse the cover URL the recognition chain already resolved
// (its search runs on the original file tags, which may differ from the
// stored title after a user edit). The download runs outside the lock so a
// slow upstream cannot stall other covers; failures are memoized for the
// cooldown window.
func (m *CoverManager) ImportTrackCoverURL(ctx context.Context, libraryID string, track *domain.Track, album *domain.Album, coverURL string) error {
	if m.recentFail(track.ID) {
		return fmt.Errorf("cover import recently failed for %s", track.ID)
	}
	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	if track.CoverImageID != nil {
		if img, err := m.images.FindByID(ctx, *track.CoverImageID); err == nil && imageFilesIntact(img) {
			m.extractMu.Unlock()
			return nil
		}
	}
	m.extractMu.Unlock()

	data, err := fetchImage(ctx, coverURL)
	if err != nil {
		m.noteFail(track.ID)
		return err
	}
	data, err = encodeCoverJPEG(ctx, data)
	if err != nil {
		m.noteFail(track.ID)
		return err
	}

	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	defer m.extractMu.Unlock()
	// Re-check the current DB state by owner: a concurrent request may have
	// imported the cover during the download window, which the caller's stale
	// track pointer cannot see.
	img, err := m.currentImportCover(ctx, track)
	if err != nil {
		return err
	}
	if img != nil && (isEditedTrackCover(img) || imageFilesIntact(img)) {
		return nil
	}
	if err := m.importTrackCoverLocked(ctx, libraryID, track, album, data, "network"); err != nil {
		m.noteFail(track.ID)
		return err
	}
	m.clearFail(track.ID)
	return nil
}

// ImportArtistCoverURL downloads an artist avatar from a platform-provided
// URL and imports it with the "network" source: the original is written to
// {images}/artist/artist_{id}.jpg (with a 256px thumbnail when larger), an
// images row (owner_type "artist", no library) is created, and the artist's
// cover_image_id is pointed at it. The download runs outside the lock so a
// slow upstream cannot stall other covers; failures are memoized for the
// cooldown window.
func (m *CoverManager) ImportArtistCoverURL(ctx context.Context, artist *domain.Artist, coverURL string) error {
	if artist == nil || artist.ID == "" {
		return fmt.Errorf("artist cover import: nil artist")
	}
	key := "artist:" + artist.ID
	if m.recentFail(key) {
		return fmt.Errorf("artist cover import recently failed for %s", artist.ID)
	}
	// Fast path under the lock before any download: an intact cover already
	// present short-circuits the whole network fetch.
	m.extractMu.Lock()
	if artist.CoverImageID != nil {
		if img, err := m.images.FindByID(ctx, *artist.CoverImageID); err == nil && imageFilesIntact(img) {
			m.extractMu.Unlock()
			return nil
		}
	}
	m.extractMu.Unlock()

	data, err := fetchImage(ctx, coverURL)
	if err != nil {
		m.noteFail(key)
		return err
	}
	data, err = encodeCoverJPEG(ctx, data)
	if err != nil {
		m.noteFail(key)
		return err
	}

	m.extractMu.Lock()
	defer m.extractMu.Unlock()
	// Re-check the current DB state by owner: a concurrent request may have
	// imported the cover during the download window. When an orphan row exists
	// (images row present but the artist pointer is nil), repair the pointer
	// instead of returning with the avatar still unreferenced.
	if img, err := m.images.FindByOwner(ctx, "artist", artist.ID); err == nil && imageFilesIntact(img) {
		if artist.CoverImageID == nil || *artist.CoverImageID != img.ID {
			artist.CoverImageID = &img.ID
			if uerr := m.artists.Update(ctx, artist); uerr != nil {
				logger.Error("[cover] artist cover pointer repair error for %s: %v", artist.ID, uerr)
			}
		}
		return nil
	}
	if err := m.importArtistCoverLocked(ctx, artist, data, "network"); err != nil {
		m.noteFail(key)
		return err
	}
	m.clearFail(key)
	return nil
}

// importArtistCoverLocked runs the artist avatar import pipeline: files are
// staged under temporary names, then the row is created, then the artist
// pointer is updated, and only then are the files committed. Caller must hold
// extractMu and pass JPEG-encoded avatar bytes.
func (m *CoverManager) importArtistCoverLocked(ctx context.Context, artist *domain.Artist, data []byte, source string) error {
	dir := filepath.Join(m.imagesDir, "artist")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	mainPath := CoverPath(m.imagesDir, "artist", "artist", artist.ID, "jpg")
	thumbPath := filepath.Join(dir, fmt.Sprintf("artist_%s_256.jpg", artist.ID))
	format, w, h, hash := imageInfo(data)

	// Content unchanged: the existing row and cover_image_id stay untouched,
	// only the files are (re)written.
	if artist.CoverImageID != nil {
		if old, err := m.images.FindByID(ctx, *artist.CoverImageID); err == nil && old.Hash == hash {
			if err := writeCoverFile(mainPath, data); err != nil {
				return err
			}
			if w > 256 || h > 256 {
				if err := resizeCoverThumbnail(ctx, data, thumbPath, 256); err != nil {
					logger.Error("[cover] artist thumbnail resize error for %s: %v", artist.ID, err)
				}
			} else {
				os.Remove(thumbPath)
			}
			return nil
		}
	}

	tmpMain := mainPath + ".tmp"
	if err := os.WriteFile(tmpMain, data, 0644); err != nil {
		return err
	}
	cleanupTmp := func() {
		os.Remove(tmpMain)
		os.Remove(thumbPath + ".tmp")
	}

	variants := domain.ImageVariants{}
	thumbWritten := false
	if w > 256 || h > 256 {
		tmpThumb := thumbPath + ".tmp"
		if err := resizeCoverThumbnail(ctx, data, tmpThumb, 256); err != nil {
			cleanupTmp()
			return err
		}
		if fileSize(tmpThumb) > 0 {
			sw, sh := scaledDims(w, h, 256)
			variants = append(variants, domain.ImageVariant{Path: thumbPath, Width: sw, Height: sh, Size: fileSize(tmpThumb)})
			thumbWritten = true
		}
	}
	if len(variants) == 0 {
		variants = append(variants, domain.ImageVariant{Path: mainPath, Width: w, Height: h, Size: int64(len(data))})
	}

	img := &domain.Image{
		ID:        domain.NewID(),
		OwnerType: "artist",
		OwnerID:   artist.ID,
		Source:    source,
		Path:      mainPath,
		Format:    format,
		Width:     w,
		Height:    h,
		Size:      int64(len(data)),
		Hash:      hash,
		Variants:  variants,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := m.images.Create(ctx, img); err != nil {
		cleanupTmp()
		return err
	}

	prevImageID := ""
	if artist.CoverImageID != nil {
		prevImageID = *artist.CoverImageID
	}
	artist.CoverImageID = &img.ID
	if err := m.artists.Update(ctx, artist); err != nil {
		m.images.Delete(ctx, img.ID)
		if prevImageID != "" {
			artist.CoverImageID = &prevImageID
		} else {
			artist.CoverImageID = nil
		}
		cleanupTmp()
		return err
	}

	// rollbackNewRow undoes the committed pointer change and drops the new row
	// after a file-commit failure, so the artist returns to the previous row
	// (its files may hold new bytes; the next scan re-syncs via hash).
	rollbackNewRow := func() {
		if prevImageID != "" {
			artist.CoverImageID = &prevImageID
		} else {
			artist.CoverImageID = nil
		}
		if uerr := m.artists.Update(ctx, artist); uerr != nil {
			logger.Error("[cover] artist cover rollback error for %s: %v", artist.ID, uerr)
		}
		if derr := m.images.Delete(ctx, img.ID); derr != nil {
			logger.Info("[cover] delete artist image row %s on rollback: %v", img.ID, derr)
		}
	}

	if err := os.Rename(tmpMain, mainPath); err != nil {
		cleanupTmp()
		rollbackNewRow()
		return err
	}
	if thumbWritten {
		if err := os.Rename(thumbPath+".tmp", thumbPath); err != nil {
			os.Remove(thumbPath + ".tmp")
			cleanupTmp()
			rollbackNewRow()
			return err
		}
	} else {
		os.Remove(thumbPath)
	}

	if prevImageID != "" {
		if err := m.images.Delete(ctx, prevImageID); err != nil {
			logger.Info("[cover] delete stale artist image row: %v", err)
		}
	}
	return nil
}

// importTrackCoverLocked runs the shared import pipeline: staging files
// under temporary names, the hash-split (unchanged content restores files
// only and keeps the image id stable; changed content rebuilds the row with
// create → repoint → rename → retire ordering), and the album cover
// backfill when the album has none. Caller must hold extractMu and pass
// JPEG-encoded cover bytes.
func (m *CoverManager) currentImportCover(ctx context.Context, track *domain.Track) (*domain.Image, error) {
	current, err := m.images.FindTrackCover(ctx, track.ID)
	if err == nil {
		track.CoverImageID = &current.ID
		return current, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	exists, err := m.tracks.Exists(ctx, track.ID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, sql.ErrNoRows
	}
	track.CoverImageID = nil
	return nil, nil
}

func (m *CoverManager) importTrackCoverLocked(ctx context.Context, libraryID string, track *domain.Track, album *domain.Album, data []byte, source string) error {
	// A scan or restore may be using a snapshot from before a manual save.
	current, err := m.currentImportCover(ctx, track)
	if err != nil {
		return err
	}
	if current != nil && isEditedTrackCover(current) {
		return nil
	}

	thumbDir := filepath.Join(m.imagesDir, libraryID)
	if err := os.MkdirAll(thumbDir, 0755); err != nil {
		m.noteFail(track.ID)
		return err
	}
	mainPath := CoverPath(m.imagesDir, libraryID, "track", track.ID, "jpg")
	thumbPath := filepath.Join(thumbDir, fmt.Sprintf("track_%s_64.jpg", track.ID))
	format, w, h, hash := imageInfo(data)

	// Content unchanged (a plain restore of a deleted file): the existing
	// images row and cover_image_id stay untouched, only the files are
	// written back. Content changed (replaced file / overwrite scan) or a
	// missing row: rebuild the row and refresh album rows referencing it.
	contentChanged := true
	if track.CoverImageID != nil {
		if old, err := m.images.FindByID(ctx, *track.CoverImageID); err == nil && old.Hash == hash {
			contentChanged = false
		}
	}

	// Stage files under temporary names; nothing on disk is mutated until
	// the new row exists (or, for a plain restore, until we are ready to
	// commit the files).
	tmpMain := mainPath + ".tmp"
	if err := os.WriteFile(tmpMain, data, 0644); err != nil {
		m.noteFail(track.ID)
		return err
	}
	cleanupTmp := func() {
		os.Remove(tmpMain)
		os.Remove(thumbPath + ".tmp")
	}

	var tmpThumb string
	if w > 64 || h > 64 {
		tmpThumb = thumbPath + ".tmp"
		if err := resizeCoverThumbnail(ctx, data, tmpThumb, 64); err != nil {
			// A cover whose header decodes but whose pixel data is corrupt
			// (e.g. an embedded JPEG with intact SOF but broken entropy data)
			// fails here on the full decode. Treat the failure as fatal so the
			// broken image is never persisted as the track cover. Remove the
			// staged main file too, not just the thumbnail.
			cleanupTmp()
			m.noteFail(track.ID)
			return err
		}
	}
	thumbWritten := tmpThumb != "" && fileSize(tmpThumb) > 0

	commitFiles := func() error {
		if err := os.Rename(tmpMain, mainPath); err != nil {
			cleanupTmp()
			return err
		}
		if thumbWritten {
			if err := os.Rename(tmpThumb, thumbPath); err != nil {
				os.Remove(tmpThumb)
				cleanupTmp()
				return err
			}
		} else {
			// Small source: drop any stale thumbnail and reference the
			// original.
			os.Remove(thumbPath)
		}
		return nil
	}

	// rollbackNewRow undoes a committed pointer change and removes the new
	// row after a file-commit failure, so the track returns to the previous
	// row (its files may hold new bytes; the next scan re-syncs via hash).
	rollbackNewRow := func(newImgID, prevImageID string) {
		if prevImageID != "" {
			m.tracks.SetCoverImage(ctx, track.ID, prevImageID)
		}
		m.images.Delete(ctx, newImgID)
	}

	if contentChanged {
		variants := domain.ImageVariants{}
		if thumbWritten {
			sw, sh := scaledDims(w, h, 64)
			variants = append(variants, domain.ImageVariant{Path: thumbPath, Width: sw, Height: sh, Size: fileSize(tmpThumb)})
		} else {
			variants = append(variants, domain.ImageVariant{Path: mainPath, Width: w, Height: h, Size: int64(len(data))})
		}

		img := &domain.Image{
			ID:        domain.NewID(),
			LibraryID: libraryID,
			OwnerType: "track",
			OwnerID:   track.ID,
			Source:    source,
			Path:      mainPath,
			Format:    format,
			Width:     w,
			Height:    h,
			Size:      int64(len(data)),
			Hash:      hash,
			Variants:  variants,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}
		if err := m.images.Create(ctx, img); err != nil {
			cleanupTmp()
			m.noteFail(track.ID)
			return err
		}

		// Repoint the track before touching the files: a commit failure then
		// rolls back the pointer and drops the new row, leaving the previous
		// row authoritative.
		prevImageID := ""
		if track.CoverImageID != nil {
			prevImageID = *track.CoverImageID
		}
		if err := m.tracks.SetCoverImage(ctx, track.ID, img.ID); err != nil {
			m.images.Delete(ctx, img.ID)
			cleanupTmp()
			m.noteFail(track.ID)
			return err
		}

		if err := commitFiles(); err != nil {
			rollbackNewRow(img.ID, prevImageID)
			m.noteFail(track.ID)
			return err
		}

		// Files and pointer are committed; retire the stale row now.
		if prevImageID != "" {
			if err := m.images.Delete(ctx, prevImageID); err != nil {
				logger.Info("[cover] delete stale track image row: %v", err)
			}
		}
		track.CoverImageID = &img.ID

		m.refreshAlbumsReferencing(ctx, mainPath, data, w, h)
	} else {
		// Plain restore: content identical, only the files were missing.
		if err := commitFiles(); err != nil {
			m.noteFail(track.ID)
			return err
		}
	}
	m.clearFail(track.ID)

	if album != nil && album.CoverImageID == nil {
		if id, err := m.createAlbumImage(ctx, album, mainPath, data, w, h, source); err == nil {
			album.CoverImageID = &id
			if err := m.albums.Update(ctx, album); err != nil {
				logger.Error("[cover] album cover update error for %s: %v", album.ID, err)
				if derr := m.images.Delete(ctx, id); derr != nil {
					logger.Info("[cover] rollback album image row %s: %v", id, derr)
				}
				album.CoverImageID = nil
				m.noteFail("album:" + album.ID)
			} else {
				m.clearFail("album:" + album.ID)
			}
		} else {
			logger.Error("[cover] album cover create error for %s: %v", album.ID, err)
			m.noteFail("album:" + album.ID)
		}
	}
	return nil
}

// BackfillAlbumCover creates the album cover from its first cover-bearing
// track's original file without re-extracting the track. Non-destructive:
// the previous album row is only removed after the replacement row exists.
func (m *CoverManager) BackfillAlbumCover(ctx context.Context, album *domain.Album, force bool) error {
	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	defer m.extractMu.Unlock()
	return m.backfillAlbumCoverLocked(ctx, album, force, "")
}

// BackfillScannedAlbumCover rechecks the committed link and cover pointer
// after acquiring the cover lock, which serializes scans and cover edits.
func (m *CoverManager) BackfillScannedAlbumCover(ctx context.Context, trackID, albumID string) error {
	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	defer m.extractMu.Unlock()
	album, err := m.albums.FindByTrackLink(ctx, trackID, albumID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || album.CoverImageID != nil {
		return err
	}
	err = m.backfillAlbumCoverLocked(ctx, album, true, trackID)
	if errors.Is(err, ErrNoCover) {
		return nil
	}
	return err
}

func (m *CoverManager) backfillAlbumCoverLocked(ctx context.Context, album *domain.Album, force bool, scannedTrackID string) error {

	key := "album:" + album.ID
	if !force && m.recentFail(key) {
		return fmt.Errorf("album cover backfill recently failed for %s", album.ID)
	}
	// Concurrent requests serialize on the lock; if a previous request
	// already restored every file (original and variants), nothing to do.
	if album.CoverImageID != nil {
		img, err := m.images.FindByID(ctx, *album.CoverImageID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		intact := img != nil && imageFilesIntact(img)
		if intact && !force {
			return nil
		}
		if img != nil && !intact {
			data, err := os.ReadFile(img.Path)
			if err == nil {
				var files coverReplacement
				defer files.clean()
				thumb := CoverPathWithSuffix(m.imagesDir, "album", "album", album.ID, "_256", "jpg")
				for _, variant := range img.Variants {
					if variant.Path != "" && variant.Path != img.Path {
						thumb = variant.Path
						break
					}
				}
				if err := files.stageVariant(ctx, img, data, thumb, 256); err != nil {
					return err
				}
				if err := files.publish(); err != nil {
					return errors.Join(err, files.restore())
				}
				if err := m.images.Update(ctx, img); err != nil {
					return errors.Join(err, files.restore())
				}
				m.clearFail(key)
				return nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}

	tracks, err := m.tracks.FindByAlbumID(ctx, album.ID)
	if err != nil {
		return err
	}
	var trackPath string
	var data []byte
	var w, h int
	var trackImgSource string
	for i := range tracks {
		if tracks[i].CoverImageID == nil {
			continue
		}
		img, err := m.images.FindByID(ctx, *tracks[i].CoverImageID)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(img.Path)
		if err != nil {
			continue
		}
		trackPath = img.Path
		trackImgSource = img.Source
		data = b
		_, w, h, _ = imageInfo(b)
		break
	}
	if trackPath == "" {
		m.noteFail(key)
		return fmt.Errorf("album %s: %w", album.ID, ErrNoCover)
	}

	// Content unchanged (a plain restore of deleted thumbnail files): keep
	// the existing row and cover_image_id, only rewrite the 256px file so
	// clients holding the current image id keep working.
	var previous *domain.Image
	if album.CoverImageID != nil {
		previous, err = m.images.FindByID(ctx, *album.CoverImageID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if previous != nil && previous.Hash == contentHash(data) && (previous.Path == trackPath || CoverFileExists(previous.Path)) {
			if w > 256 || h > 256 {
				thumbDir := filepath.Join(m.imagesDir, "album")
				if err := os.MkdirAll(thumbDir, 0755); err != nil {
					logger.Error("[cover] album thumbnail dir create error for %s: %v", album.ID, err)
				} else {
					thumbPath := filepath.Join(thumbDir, fmt.Sprintf("album_%s_256.jpg", album.ID))
					if err := resizeCoverThumbnail(ctx, data, thumbPath, 256); err != nil {
						logger.Error("[cover] album thumbnail resize error for %s: %v", album.ID, err)
					}
				}
			}
			m.clearFail(key)
			return nil
		}
	}

	// Content changed: build the replacement first (the new 256px file
	// overwrites the deterministic path — the old bytes are being replaced
	// anyway), then repoint the album, and only then retire the stale row.
	previousID := album.CoverImageID
	var files coverReplacement
	defer files.clean()
	var stagedImage *domain.Image
	var newID string
	if scannedTrackID == "" {
		newID, err = m.createAlbumImage(ctx, album, trackPath, data, w, h, trackImgSource)
	} else {
		stagedImage = newAlbumImage(album.ID, trackPath, data, w, h, trackImgSource)
		thumb := CoverPathWithSuffix(m.imagesDir, "album", "album", album.ID, "_256", "jpg")
		err = files.stageVariant(ctx, stagedImage, data, thumb, 256)
		newID = stagedImage.ID
	}
	if err != nil {
		m.noteFail(key)
		return err
	}

	album.CoverImageID = &newID
	published := true
	if scannedTrackID == "" {
		err = m.albums.Update(ctx, album)
	} else {
		published, err = m.albums.SetMissingCoverForTrackLink(ctx, scannedTrackID, album.ID, stagedImage, files.publish)
	}
	if err != nil || !published {
		err = errors.Join(err, files.restore())
		// The new row would be orphaned; drop it and keep the previous row
		// authoritative so repeated requests do not accumulate rows.
		if scannedTrackID == "" {
			if derr := m.images.Delete(ctx, newID); derr != nil {
				logger.Info("[cover] rollback album image row %s: %v", newID, derr)
			}
		}
		album.CoverImageID = previousID
		if err != nil {
			m.noteFail(key)
		}
		return err
	}

	// The new row is already visible, so even a reused thumbnail path is
	// protected by the reference check when we retire the previous image.
	if previous != nil {
		if err := m.deleteAlbumImage(ctx, previous); err != nil {
			logger.Info("[cover] delete stale album image row: %v", err)
		}
	}
	m.clearFail(key)
	return nil
}

// createAlbumImage builds an album cover row that references a track's
// original file. The 256px thumbnail is written to the album directory only
// when the source is larger and the resize succeeds; otherwise the variant
// references the original. Album covers are shared across libraries and
// carry no library id. source records where the cover came from
// ("embedded"/"network") so the row does not mislabel a network cover.
// Returns the new images-row id.
func (m *CoverManager) createAlbumImage(ctx context.Context, album *domain.Album, trackMainPath string, data []byte, w, h int, source string) (string, error) {
	variants := domain.ImageVariants{}
	thumbPath := filepath.Join(m.imagesDir, "album", fmt.Sprintf("album_%s_256.jpg", album.ID))
	if w > 256 || h > 256 {
		thumbDir := filepath.Join(m.imagesDir, "album")
		if err := os.MkdirAll(thumbDir, 0755); err != nil {
			return "", err
		}
		if err := resizeCoverThumbnail(ctx, data, thumbPath, 256); err != nil {
			logger.Error("[cover] album thumbnail resize error for %s: %v", album.ID, err)
		}
		if fileSize(thumbPath) > 0 {
			sw, sh := scaledDims(w, h, 256)
			variants = append(variants, domain.ImageVariant{Path: thumbPath, Width: sw, Height: sh, Size: fileSize(thumbPath)})
		}
	} else {
		// Small source: drop any stale thumbnail and reference the original.
		os.Remove(thumbPath)
	}
	if len(variants) == 0 {
		variants = append(variants, domain.ImageVariant{Path: trackMainPath, Width: w, Height: h, Size: int64(len(data))})
	}

	img := newAlbumImage(album.ID, trackMainPath, data, w, h, source)
	img.Variants = variants
	if err := m.images.Create(ctx, img); err != nil {
		return "", err
	}
	return img.ID, nil
}

func newAlbumImage(albumID, trackMainPath string, data []byte, w, h int, source string) *domain.Image {
	return &domain.Image{
		ID:        domain.NewID(),
		OwnerType: "album",
		OwnerID:   albumID,
		Source:    source,
		Path:      trackMainPath,
		Format:    imageFormat(data),
		Width:     w,
		Height:    h,
		Size:      int64(len(data)),
		Hash:      contentHash(data),
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
}

// refreshAlbumsReferencing updates album rows whose original points at the
// given track path after the track was re-extracted: metadata (format,
// dimensions, hash, size) is refreshed and the 256px thumbnail regenerated
// so album covers do not serve stale data.
func (m *CoverManager) refreshAlbumsReferencing(ctx context.Context, path string, data []byte, w, h int) {
	imgs, err := m.images.FindByPath(ctx, "album", path)
	if err != nil {
		logger.Info("[cover] find albums referencing %s: %v", path, err)
		return
	}
	for i := range imgs {
		img := &imgs[i]
		img.Format = imageFormat(data)
		img.Width = w
		img.Height = h
		img.Size = int64(len(data))
		img.Hash = contentHash(data)
		img.UpdatedAt = time.Now()
		img.Variants = domain.ImageVariants{}
		thumbPath := filepath.Join(m.imagesDir, "album", fmt.Sprintf("album_%s_256.jpg", img.OwnerID))
		if w > 256 || h > 256 {
			if err := resizeCoverThumbnail(ctx, data, thumbPath, 256); err != nil {
				logger.Error("[cover] refresh thumbnail resize error for %s: %v", img.OwnerID, err)
			}
			if fileSize(thumbPath) > 0 {
				sw, sh := scaledDims(w, h, 256)
				img.Variants = append(img.Variants, domain.ImageVariant{Path: thumbPath, Width: sw, Height: sh, Size: fileSize(thumbPath)})
			}
		} else {
			// Small source: drop any stale thumbnail and reference the
			// original.
			os.Remove(thumbPath)
		}
		if len(img.Variants) == 0 {
			img.Variants = append(img.Variants, domain.ImageVariant{Path: path, Width: w, Height: h, Size: int64(len(data))})
		}
		if err := m.images.Update(ctx, img); err != nil {
			logger.Info("[cover] refresh album row %s: %v", img.ID, err)
		}
	}
}

// DeleteTrackCovers removes the track's images row(s) and files, plus any
// album rows that referenced the track original (their covers become null
// through the foreign key).
func (m *CoverManager) DeleteTrackCovers(ctx context.Context, libraryID, trackID string) error {
	m.extractMu.Lock()
	defer m.extractMu.Unlock()

	img, err := m.images.FindTrackCover(ctx, trackID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return m.deleteTrackCoversLocked(ctx, libraryID, trackID, img)
}

func (m *CoverManager) deleteTrackCoversLocked(ctx context.Context, libraryID, trackID string, img *domain.Image) error {
	if img != nil && isEditedTrackCover(img) && img.Path != CoverPath(m.imagesDir, libraryID, "track", trackID, "jpg") {
		if err := m.removeUnusedCoverFiles(ctx, img, img.ID); err != nil {
			return err
		}
	}
	for _, ext := range []string{"jpg", "png"} {
		mainPath := CoverPath(m.imagesDir, libraryID, "track", trackID, ext)
		if err := m.deleteAlbumsReferencing(ctx, mainPath); err != nil {
			return err
		}
	}
	if err := m.images.DeleteByOwner(ctx, "track", trackID); err != nil {
		return err
	}
	os.Remove(CoverPath(m.imagesDir, libraryID, "track", trackID, "jpg"))
	os.Remove(CoverPath(m.imagesDir, libraryID, "track", trackID, "png"))
	os.Remove(CoverPathWithSuffix(m.imagesDir, libraryID, "track", trackID, "_64", "jpg"))
	return nil
}

// DeleteAlbumCovers removes the album's images row(s) and files.
func (m *CoverManager) DeleteAlbumCovers(ctx context.Context, albumID string) error {
	m.extractMu.Lock()
	defer m.extractMu.Unlock()

	images, err := m.images.ListByOwner(ctx, "album", albumID)
	if err != nil {
		return err
	}
	for i := range images {
		if err := m.deleteAlbumImage(ctx, &images[i]); err != nil {
			return err
		}
	}
	RemoveAlbumCover(m.imagesDir, albumID)
	return nil
}

func (m *CoverManager) deleteAlbumImage(ctx context.Context, img *domain.Image) error {
	if err := m.removeUnusedCoverFiles(ctx, img, img.ID); err != nil {
		return err
	}
	return m.images.Delete(ctx, img.ID)
}

// DeleteArtistCovers removes the artist's images row(s) and files, including
// the 256px thumbnail written by the import pipeline (the orphan sweep cannot
// recover it once the row is deleted, since variants live on the row).
func (m *CoverManager) DeleteArtistCovers(ctx context.Context, artistID string) error {
	m.extractMu.Lock()
	defer m.extractMu.Unlock()

	if err := m.images.DeleteByOwner(ctx, "artist", artistID); err != nil {
		return err
	}
	os.Remove(CoverPath(m.imagesDir, "artist", "artist", artistID, "jpg"))
	os.Remove(CoverPathWithSuffix(m.imagesDir, "artist", "artist", artistID, "_256", "jpg"))
	return nil
}

// SweepOrphanCovers removes image rows (and their files) whose owning entity
// no longer exists. Normal flows clean covers before deleting the entity
// (and keep the row on failure), so orphans indicate an interrupted deletion
// or manual database edits. Best-effort: a row deletion failure is logged and
// the sweep continues, so one stuck row cannot block the rest. Physical files
// are only removed when no other (live) images row still references them —
// album covers share a track's original path and must not be deleted out
// from under the track. The orphan snapshot and the shared-path count run
// outside extractMu; only each orphan's file removal + row delete take the
// lock, in a short critical section, so a slow sweep does not serialize
// concurrent cover restores/imports for its whole duration.
func (m *CoverManager) SweepOrphanCovers(ctx context.Context) error {
	// Snapshot the orphan set outside the lock: orphan-ness only ever grows
	// (owners are never resurrected with the same id), so a row missed here is
	// caught by the next sweep. Holding no lock during the read keeps a slow
	// maintenance pass from serializing concurrent cover restores/imports.
	imgs, err := m.images.FindOrphans(ctx)
	if err != nil {
		return err
	}

	// Batch the shared-path detection into a single query (the old per-path
	// CountPathExcept was N×M round trips). "Shared" means referenced by a live
	// (non-snapshot) row: the orphan IDs are excluded so a path referenced only
	// by orphans being swept in this pass counts as removable — the idempotent
	// os.Remove below cleans the file up on the first orphan and the later ones
	// no-op. Concurrent imports only ever write deterministic paths of live
	// owners, never orphan paths, so a path classified removable here cannot be
	// re-referenced by a live row before the file is deleted; the only stale
	// snapshot risk is the reverse (a live reference disappearing mid-sweep via
	// a concurrent deletion), which leaves an unreferenced file on disk — the
	// same benign leak the previous whole-sweep lock allowed when the live row
	// was deleted after the sweep, just without the unbounded blocking.
	shared := map[string]struct{}{}
	if len(imgs) > 0 {
		var paths, orphanIDs []string
		for _, img := range imgs {
			orphanIDs = append(orphanIDs, img.ID)
			paths = append(paths, img.Path)
			for _, v := range img.Variants {
				if v.Path != "" {
					paths = append(paths, v.Path)
				}
			}
		}
		s, err := m.images.SharedPaths(ctx, paths, orphanIDs)
		if err != nil {
			// Uncertain shared state: never remove a file we could not verify
			// (that would risk deleting a live row's cover). Keep every row;
			// the next sweep retries.
			logger.Error("[cover] orphan shared-path check error, sweep deferred: %v", err)
			return nil
		}
		shared = s
	}

	for _, img := range imgs {
		// Short critical section per orphan: only this one row's file removal
		// and row deletion are serialized against concurrent imports/
		// backfills, so a waiting HTTP cover restore blocks for at most one
		// orphan instead of the whole sweep.
		if err := m.sweepOrphan(ctx, img, shared); err != nil {
			// File removal failure keeps the row for a later retry; a row
			// delete failure leaves the row pointing at already-gone files,
			// which the next sweep self-heals via idempotent removes.
			logger.Info("[cover] orphan cover %s kept for retry: %v", img.ID, err)
		}
	}
	return nil
}

// sweepOrphan removes one orphan's files and then its row, holding extractMu
// for the duration. The lock is released with defer so an early return or a
// panic inside the critical section cannot leak it and stall every cover
// restore/import. Files are removed while the row still exists: a failed
// removal keeps the row so the next sweep retries. (Deleting the row first
// would leak the files permanently — FindOrphans can no longer see them.) Only
// after every file was handled is the row dropped.
func (m *CoverManager) sweepOrphan(ctx context.Context, img domain.Image, shared map[string]struct{}) error {
	if err := m.extractMu.LockContext(ctx); err != nil {
		return err
	}
	defer m.extractMu.Unlock()

	if err := m.removeOrphanCoverFiles(ctx, img, shared); err != nil {
		return err
	}
	return m.images.Delete(ctx, img.ID)
}

// removeOrphanCoverFiles deletes an orphan's own files, skipping any path
// still referenced by a live image row (shared — e.g. album rows sharing a
// live track's original). Multiple orphans may share a path among themselves
// (both were referencing the same deleted track original); the idempotent
// os.Remove means the first one removes the file and the rest no-op, so no
// per-orphan reference bookkeeping is needed. An error is returned when any
// path could not be removed, so the caller keeps the row and retries next
// sweep. A shared path is not an error — the file is kept and the row is still
// safe to drop. Caller must hold extractMu.
func (m *CoverManager) removeOrphanCoverFiles(ctx context.Context, img domain.Image, shared map[string]struct{}) error {
	paths := []string{img.Path}
	for _, v := range img.Variants {
		if v.Path != "" {
			paths = append(paths, v.Path)
		}
	}
	retry := false
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, isShared := shared[p]; isShared {
			continue // still referenced by a live row; keep the file
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			logger.Info("[cover] remove orphan cover file %s: %v", p, err)
			retry = true
		}
	}
	if retry {
		return errors.New("some orphan cover files were not removed")
	}
	return nil
}

func (m *CoverManager) deleteAlbumsReferencing(ctx context.Context, path string) error {
	imgs, err := m.images.FindByPath(ctx, "album", path)
	if err != nil {
		return err
	}
	for i := range imgs {
		if err := m.deleteAlbumImage(ctx, &imgs[i]); err != nil {
			return err
		}
	}
	return nil
}

// imageFilesIntact reports whether the original and every recorded variant
// of an images row exist on disk. Used by the locked re-check so a
// concurrent request that just restored the files short-circuits.
func imageFilesIntact(img *domain.Image) bool {
	if !CoverFileExists(img.Path) {
		return false
	}
	for _, v := range img.Variants {
		if !CoverFileExists(v.Path) {
			return false
		}
	}
	return true
}

// ImageVariantPath picks the file to serve for a requested size: the largest
// variant that fits within the target (64/256); when the best fitting variant
// is far below the target (e.g. a track's 64px thumb for a 256 request) or no
// variant fits, the original is served. A missing or zero size resolves to
// the original.
func ImageVariantPath(img *domain.Image, size int) string {
	target := 0
	switch {
	case size > 256:
		target = 0
	case size > 64:
		target = 256
	case size > 0:
		target = 64
	default:
		target = 0
	}
	if target == 0 {
		return img.Path
	}
	best := ""
	bestWidth := 0
	for _, v := range img.Variants {
		if v.Width > 0 && v.Width <= target && v.Width > bestWidth {
			best = v.Path
			bestWidth = v.Width
		}
	}
	if best != "" && bestWidth >= target/2 {
		return best
	}
	return img.Path
}

// ensureJPEG re-encodes non-JPEG cover bytes (PNG/GIF/WebP/...) as JPEG so
// every original is stored as .jpg. Payloads that cannot be decoded (e.g.
// AVIF) are rejected so they are never persisted under a .jpg path with a
// wrong content type. JPEG input is detected via the header only and returned
// as-is — a full decode is only performed for formats that actually need
// re-encoding, keeping the memory cost of a large cover bounded.
func encodeCoverJPEG(ctx context.Context, data []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode cover image: %w", err)
	}
	// Reject only empty canvases (a validity check). No pixel-size ceiling is
	// enforced here: this function serves the local embedded-cover path, and
	// local files are trusted. The network path applies its own
	// maxCoverDimension cap in fetchImageWithClient before the download.
	if cfg.Width == 0 || cfg.Height == 0 {
		return nil, fmt.Errorf("decode cover image: empty dimensions")
	}
	if format == "jpeg" {
		return data, nil
	}
	if err := coverPixels.LockContext(ctx); err != nil {
		return nil, err
	}
	defer coverPixels.Unlock()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode cover image: %w", err)
	}
	var buf bytes.Buffer
	if format == "webp" {
		src = orientedCover(src, webpOrientation(data))
	}
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 90}); err != nil {
		return nil, fmt.Errorf("encode cover as jpeg: %w", err)
	}
	return buf.Bytes(), nil
}

func scaledDims(w, h, limit int) (int, int) {
	if w <= limit && h <= limit {
		return w, h
	}
	scale := float64(limit) / float64(w)
	if h > w {
		scale = float64(limit) / float64(h)
	}
	return max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))
}

func fileSize(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return 0
}

func imageFormat(data []byte) string {
	format, _, _, _ := imageInfo(data)
	return format
}

func imageInfo(data []byte) (format string, w, h int, hash string) {
	if cfg, f, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		format, w, h = f, cfg.Width, cfg.Height
	}
	return format, w, h, contentHash(data)
}

func contentHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
