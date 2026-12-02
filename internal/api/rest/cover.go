package rest

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gorilla/mux"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/config"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/cache"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/metadata"
	"github.com/sonicore/server/internal/infrastructure/repository"
)

type CoverHandler struct {
	LibraryEdits LibraryEditGate
	db           *sql.DB
	sessionStore *cache.SessionStore
	trackRepo    *repository.TrackRepo
	albumRepo    *repository.AlbumRepo
	images       *repository.ImageRepo
	perm         *middleware.PermissionChecker
	covers       *metadata.CoverManager
	previews     coverPreviews
	saveSlots    chan struct{}
}

func NewCoverHandler(db *sql.DB, imagesDir, cacheDir string, sessionStore *cache.SessionStore, covers *metadata.CoverManager) *CoverHandler {
	if covers == nil {
		// Standalone fallback (tests): no platform chain for network
		// covers; the server always passes the shared manager.
		covers = metadata.NewCoverManager(imagesDir, db, nil)
	}
	return &CoverHandler{
		db:           db,
		sessionStore: sessionStore,
		trackRepo:    repository.NewTrackRepo(db),
		albumRepo:    repository.NewAlbumRepo(db),
		images:       repository.NewImageRepo(db),
		perm:         middleware.NewPermissionChecker(db),
		covers:       covers,
		previews:     coverPreviews{dir: config.CoverPreviewDir(cacheDir), items: make(map[string]coverPreview)},
		saveSlots:    make(chan struct{}, 2),
	}
}

// Serve resolves the cover by images-row id (the cover_image_id clients get
// from the API). A missing file triggers an on-demand single-track
// re-extraction before serving.
func (h *CoverHandler) Serve(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	session := vars["session"]
	imageID := vars["imageId"]

	if session == "" {
		http.Error(w, "missing session", http.StatusUnauthorized)
		return
	}
	userID, err := h.sessionStore.Validate(r.Context(), session)
	if err != nil {
		http.Error(w, "invalid session", http.StatusUnauthorized)
		return
	}
	if imageID == "" {
		http.Error(w, "missing imageId", http.StatusBadRequest)
		return
	}

	size := 0
	if s := r.URL.Query().Get("size"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 0 {
			http.Error(w, "invalid size", http.StatusBadRequest)
			return
		}
		size = v
	}

	ctx := r.Context()

	img, err := h.images.FindByID(ctx, imageID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "cover not found", http.StatusNotFound)
		return
	}
	if err != nil {
		logger.Error("[cover] image lookup error: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Album/artist covers are shared and carry no library (never gated);
	// track covers always belong to a library and fail closed when the row
	// is missing one.
	if img.OwnerType == "track" && (img.LibraryID == "" || !h.perm.IsMember(ctx, img.LibraryID, userID)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	p := metadata.ImageVariantPath(img, size)
	// Serving existing files is read-only; on-demand recovery writes cover
	// metadata. Shared album covers have no single library to reserve.
	busy := false
	if !metadata.CoverFileExists(p) && (img.OwnerType == "track" || img.OwnerType == "album") {
		func() {
			if h.LibraryEdits != nil {
				release, ok := h.LibraryEdits.TryBeginLibraryEdit(img.LibraryID)
				if !ok {
					busy = true
					return
				}
				defer release()
			}
			switch img.OwnerType {
			case "track":
				// Restore on demand through the unified flow: embedded cover
				// first, then the platform chain (the track's metadata source)
				// when the file carries none. The track's images row may be
				// replaced, so re-resolve afterwards.
				if track, terr := h.trackRepo.FindByID(ctx, img.OwnerID); terr == nil {
					var album *domain.Album
					if len(track.Albums) > 0 {
						a, aerr := h.albumRepo.FindByID(ctx, track.Albums[0].AlbumID)
						if aerr != nil && !errors.Is(aerr, sql.ErrNoRows) {
							logger.Info("[cover] album lookup for %s: %v", track.Albums[0].AlbumID, aerr)
						} else {
							album = a
						}
					}
					if err := h.covers.EnsureTrackCover(ctx, track.LibraryID, track, album, false, true); err != nil {
						logger.Error("[cover] on-demand restoration for %s failed: %v", track.ID, err)
					} else if track.CoverImageID != nil {
						nimg, nerr := h.images.FindByID(ctx, *track.CoverImageID)
						if nerr != nil {
							logger.Info("[cover] re-resolve track image %s: %v", *track.CoverImageID, nerr)
						} else {
							img = nimg
							p = metadata.ImageVariantPath(img, size)
						}
					}
				}
			case "album":
				// Restore from the first cover-bearing track of the album.
				if album, aerr := h.albumRepo.FindByID(ctx, img.OwnerID); aerr == nil {
					if err := h.covers.BackfillAlbumCover(ctx, album, false); err != nil {
						logger.Error("[cover] on-demand album cover restore for %s failed: %v", album.ID, err)
					} else if album.CoverImageID != nil {
						nimg, nerr := h.images.FindByID(ctx, *album.CoverImageID)
						if nerr != nil {
							logger.Info("[cover] re-resolve album image %s: %v", *album.CoverImageID, nerr)
						} else {
							img = nimg
							p = metadata.ImageVariantPath(img, size)
						}
					}
				}
			}
		}()
	}
	if !metadata.CoverFileExists(p) && metadata.CoverFileExists(img.Path) {
		p = img.Path
	}
	if !metadata.CoverFileExists(p) {
		if busy {
			writeCodedError(w, http.StatusConflict, domain.ErrLibScanBusy)
			return
		}
		http.Error(w, "cover not found", http.StatusNotFound)
		return
	}
	file, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "could not open cover", http.StatusInternalServerError)
		return
	}
	defer file.Close()
	// Hash the opened representation, then serve that same file descriptor.
	// A restored thumbnail and its original fallback have different bytes.
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		http.Error(w, "could not read cover", http.StatusInternalServerError)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "could not read cover", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, hash.Sum(nil)))
	// Do not use a second, timestamp-based validator for a URL whose
	// selected representation can change without advancing its mtime.
	http.ServeContent(w, r, filepath.Base(p), time.Time{}, file)
}
