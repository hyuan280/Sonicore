package rest

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/config"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/metadata"
)

const coverPreviewTTL = 20 * time.Minute
const maxCoverPreviews = 64
const maxGeneratingCoverPreviews = 4

type coverPreview struct {
	path, user, track, source string
	expires                   time.Time
	fingerprint               string
	lastUsed                  time.Time
}

type coverPreviews struct {
	dir        string
	mu         sync.Mutex
	items      map[string]coverPreview
	generating map[[4]string]bool
}

var errCoverPreviewsFull = errors.New("too many cover previews")

func (p *coverPreviews) reserve(user, track, source, fingerprint string) (string, func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := [4]string{user, track, source, fingerprint}
	var oldestID string
	var oldest time.Time
	now := time.Now()
	for id, item := range p.items {
		if !now.Before(item.expires) {
			p.discard(id)
			continue
		}
		if [4]string{item.user, item.track, item.source, item.fingerprint} == key {
			item.lastUsed = now
			p.items[id] = item
			return id, nil, nil
		}
		if oldestID == "" || item.lastUsed.Before(oldest) {
			oldestID, oldest = id, item.lastUsed
		}
	}
	if p.generating[key] || len(p.generating) >= maxGeneratingCoverPreviews {
		return "", nil, errCoverPreviewsFull
	}
	if len(p.items)+len(p.generating) >= maxCoverPreviews {
		p.discard(oldestID)
	}
	if p.generating == nil {
		p.generating = make(map[[4]string]bool)
	}
	p.generating[key] = true
	return "", func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.generating, key)
	}, nil
}

func (p *coverPreviews) add(user, track, source, fingerprint string, data []byte) (string, error) {
	if err := os.MkdirAll(p.dir, 0755); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(p.dir, "cover-*.jpg")
	if err != nil {
		return "", err
	}
	_, err = file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(err, closeErr); err != nil {
		os.Remove(file.Name())
		return "", err
	}
	id := domain.NewID()
	p.mu.Lock()
	now := time.Now()
	p.items[id] = coverPreview{path: file.Name(), user: user, track: track, source: source, fingerprint: fingerprint, expires: now.Add(coverPreviewTTL), lastUsed: now}
	p.mu.Unlock()
	time.AfterFunc(coverPreviewTTL, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.discard(id)
	})
	return id, nil
}

// discard is called while holding mu. Failed unlinks are retried by maintenance.
func (p *coverPreviews) discard(id string) {
	if item, ok := p.items[id]; ok {
		delete(p.items, id)
		_ = os.Remove(item.path)
	}
}

func SweepCoverPreviewFiles(cacheDir string) error {
	dir := config.CoverPreviewDir(cacheDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var sweepErr error
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "cover-") || !strings.HasSuffix(entry.Name(), ".jpg") {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > coverPreviewTTL {
			err = os.Remove(filepath.Join(dir, entry.Name()))
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			sweepErr = errors.Join(sweepErr, err)
		}
	}
	return sweepErr
}

func (p *coverPreviews) open(id, user, track, fingerprint string) (*os.File, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	item, ok := p.items[id]
	if !ok || item.user != user || item.track != track || !time.Now().Before(item.expires) ||
		(item.source == "network" && item.fingerprint != fingerprint) {
		return nil, "", os.ErrNotExist
	}
	f, err := os.Open(item.path)
	if err == nil {
		item.lastUsed = time.Now()
		p.items[id] = item
	}
	return f, item.source, err
}

func (h *CoverHandler) editableTrack(w http.ResponseWriter, r *http.Request) *domain.Track {
	w.Header().Set("Cache-Control", "private, no-store")
	if !middleware.CanManageTrackMetadata(r.Context()) {
		writeCodedError(w, http.StatusForbidden, domain.ErrAuthInsufficientPerms)
		return nil
	}
	track, err := h.trackRepo.FindByID(r.Context(), mux.Vars(r)["trackId"])
	if errors.Is(err, sql.ErrNoRows) {
		writeCodedError(w, http.StatusNotFound, domain.ErrMetaTrackNotFound)
		return nil
	}
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return nil
	}
	return track
}

func (h *CoverHandler) EditState(w http.ResponseWriter, r *http.Request) {
	track := h.editableTrack(w, r)
	if track == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cover_image_id":           track.CoverImageID,
		"has_network_cover_source": h.covers.HasNetworkCoverSource(),
	})
}

func (h *CoverHandler) EditCurrent(w http.ResponseWriter, r *http.Request) {
	track := h.editableTrack(w, r)
	if track == nil {
		return
	}
	img, err := h.images.FindTrackCover(r.Context(), track.ID)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		logger.Info("[cover] query current cover for %s: %v", track.ID, err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	file, err := os.Open(img.Path)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		logger.Info("[cover] open current cover for %s: %v", track.ID, err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	defer file.Close()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, filepath.Base(img.Path), img.UpdatedAt, file)
}

func (h *CoverHandler) CreatePreview(w http.ResponseWriter, r *http.Request) {
	track := h.editableTrack(w, r)
	if track == nil {
		return
	}
	source := r.URL.Query().Get("source")
	if source != "embedded" && source != "network" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	user := middleware.GetUserID(ctx)
	var fingerprint string
	if source == "network" {
		fingerprint = metadata.NetworkCoverFingerprint(track)
	}
	id, release, err := h.previews.reserve(user, track.ID, source, fingerprint)
	if errors.Is(err, errCoverPreviewsFull) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many cover previews"})
		return
	}
	if id != "" {
		h.writeCoverPreview(w, http.StatusOK, id)
		return
	}
	defer release()
	data, err := h.covers.PreviewTrackCover(ctx, track, source)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		writeCodedError(w, http.StatusGatewayTimeout, domain.ErrInternal)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, metadata.ErrCoverTooLarge) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Cover image is too large"})
		return
	}
	if errors.Is(err, metadata.ErrInvalidCover) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "Invalid cover image"})
		return
	}
	if errors.Is(err, metadata.ErrNoCover) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "No cover from this source"})
		return
	}
	if err != nil {
		logger.Info("[cover] %s preview for %s: %v", source, track.ID, err)
		writeCodedError(w, http.StatusBadGateway, domain.ErrInternal)
		return
	}
	id, err = h.previews.add(user, track.ID, source, fingerprint, data)
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	if ctx.Err() != nil {
		h.previews.mu.Lock()
		h.previews.discard(id)
		h.previews.mu.Unlock()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			writeCodedError(w, http.StatusGatewayTimeout, domain.ErrInternal)
		}
		return
	}
	h.writeCoverPreview(w, http.StatusCreated, id)
}

func (h *CoverHandler) writeCoverPreview(w http.ResponseWriter, status int, id string) {
	h.previews.mu.Lock()
	item := h.previews.items[id]
	h.previews.mu.Unlock()
	writeJSON(w, status, map[string]any{"id": id, "ttl_ms": max(0, time.Until(item.expires).Milliseconds())})
}

func (h *CoverHandler) DiscardPreview(w http.ResponseWriter, r *http.Request) {
	if !middleware.CanManageTrackMetadata(r.Context()) {
		writeCodedError(w, http.StatusForbidden, domain.ErrAuthInsufficientPerms)
		return
	}
	vars := mux.Vars(r)
	h.previews.mu.Lock()
	defer h.previews.mu.Unlock()
	id := vars["previewId"]
	if item, ok := h.previews.items[id]; ok && item.user == middleware.GetUserID(r.Context()) && item.track == vars["trackId"] {
		h.previews.discard(id)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *CoverHandler) GetPreview(w http.ResponseWriter, r *http.Request) {
	track := h.editableTrack(w, r)
	if track == nil {
		return
	}
	id := mux.Vars(r)["previewId"]
	file, _, err := h.previews.open(id, middleware.GetUserID(r.Context()), track.ID, metadata.NetworkCoverFingerprint(track))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "cover.jpg", time.Time{}, file)
}

func (h *CoverHandler) SaveCover(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 52*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	previewID := r.URL.Query().Get("preview")
	if previewID == "" {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(35 * time.Second))
	}
	track := h.editableTrack(w, r)
	if track == nil {
		return
	}
	select {
	case h.saveSlots <- struct{}{}:
		defer func() { <-h.saveSlots }()
	default:
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many cover saves"})
		return
	}
	var data []byte
	var err error
	source := "user"
	var fingerprint string
	if previewID != "" {
		fingerprint = metadata.NetworkCoverFingerprint(track)
		file, previewSource, openErr := h.previews.open(previewID, middleware.GetUserID(r.Context()), track.ID, fingerprint)
		if openErr != nil {
			writeJSON(w, http.StatusGone, map[string]string{"error": "Cover preview expired"})
			return
		}
		defer file.Close()
		source = previewSource
		if source != "network" {
			fingerprint = ""
		}
		data, err = io.ReadAll(file)
	} else {
		data, err = metadata.ReadCoverUploadContext(ctx, r.Body)
		var readErr net.Error
		if errors.As(err, &readErr) && readErr.Timeout() {
			writeCodedError(w, http.StatusRequestTimeout, domain.ErrInvalidBody)
			return
		}
		if errors.Is(err, metadata.ErrCoverTooLarge) {
			writeCodedError(w, http.StatusRequestEntityTooLarge, domain.ErrInvalidBody)
			return
		}
		if errors.Is(err, metadata.ErrInvalidCover) {
			writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
			return
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		writeCodedError(w, http.StatusGatewayTimeout, domain.ErrInternal)
		return
	}
	if err == nil {
		release := beginLibraryEdit(w, h.LibraryEdits, track.LibraryID)
		if release == nil {
			return
		}
		defer release()
		if h.LibraryEdits != nil {
			track = h.editableTrack(w, r)
			if track == nil {
				return
			}
		}
		var img *domain.Image
		img, err = h.covers.SaveTrackCoverPreview(ctx, track, source, data, fingerprint)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]string{"cover_image_id": img.ID})
			return
		}
	}
	if errors.Is(err, metadata.ErrStaleCoverPreview) {
		writeJSON(w, http.StatusGone, map[string]string{"error": "Cover preview expired"})
		return
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		writeCodedError(w, http.StatusGatewayTimeout, domain.ErrInternal)
		return
	}
	logger.Info("[cover] save manual cover for %s: %v", track.ID, err)
	writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
}
