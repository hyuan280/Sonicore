package rest

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/gorilla/mux"
	"github.com/lib/pq"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/service"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/lyrics"
	"github.com/sonicore/server/internal/infrastructure/metadata"
	"github.com/sonicore/server/internal/infrastructure/player"
	"github.com/sonicore/server/internal/infrastructure/repository"
)

type LibraryHandler struct {
	db          *sql.DB
	libraryRepo *repository.LibraryRepo
	userRepo    *repository.UserRepo
	perm        *middleware.PermissionChecker
	imagesDir   string
	lyricsDir   string
	covers      *metadata.CoverManager
	manager     *player.EngineManager
	scanner     *service.ScannerService
}

// NewLibraryHandler builds the library handler. covers is the shared cover
// manager (may be nil; a private one is created then — sharing serializes
// cover mutations against the scanner and cover-handler paths). scanner is
// used to cancel a running scan when its library is deleted (may be nil in
// tests).
func NewLibraryHandler(db *sql.DB, imagesDir, lyricsDir string, covers *metadata.CoverManager, manager *player.EngineManager, scanner *service.ScannerService) *LibraryHandler {
	if covers == nil {
		covers = metadata.NewCoverManager(imagesDir, db, nil)
	}
	return &LibraryHandler{
		db:          db,
		libraryRepo: repository.NewLibraryRepo(db),
		userRepo:    repository.NewUserRepo(db),
		perm:        middleware.NewPermissionChecker(db),
		imagesDir:   imagesDir,
		lyricsDir:   lyricsDir,
		covers:      covers,
		manager:     manager,
		scanner:     scanner,
	}
}

type createLibraryRequest struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Mode string `json:"metadata_storage_mode"`
}

type addMemberRequest struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
}

func (h *LibraryHandler) Create(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		writeCodedError(w, http.StatusUnauthorized, domain.ErrUnauthorized)
		return
	}

	var req createLibraryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}

	if req.Name == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLibNameRequired)
		return
	}

	mode := req.Mode
	if mode == "" {
		mode = "database"
	} else if mode != "database" && mode != "sidecar" && mode != "both" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLibInvalidStorageMode)
		return
	}

	now := time.Now()
	lib := &domain.Library{
		ID:                  domain.NewID(),
		Name:                req.Name,
		Path:                req.Path,
		OwnerID:             userID,
		MetadataStorageMode: mode,
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	if err := h.libraryRepo.Create(r.Context(), lib); err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLibCreateFailed)
		return
	}

	member := &domain.LibraryMember{
		LibraryID: lib.ID,
		UserID:    userID,
		Role:      "owner",
		JoinedAt:  now,
	}
	h.libraryRepo.AddMember(r.Context(), member)

	writeJSON(w, http.StatusCreated, lib)
}

func (h *LibraryHandler) List(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		writeCodedError(w, http.StatusUnauthorized, domain.ErrUnauthorized)
		return
	}

	var libraries []domain.Library
	var err error
	manage := r.URL.Query().Get("manage") == "1"
	if manage {
		if !middleware.CanManageTrackMetadata(r.Context()) {
			writeCodedError(w, http.StatusForbidden, domain.ErrAuthInsufficientPerms)
			return
		}
		libraries, err = h.libraryRepo.FindAll(r.Context())
	} else {
		libraries, err = h.libraryRepo.FindByUserID(r.Context(), userID)
	}
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLibListFailed)
		return
	}
	if libraries == nil {
		libraries = []domain.Library{}
	}
	if manage {
		roles, err := h.libraryRepo.MemberRoles(r.Context(), userID)
		if err != nil {
			writeCodedError(w, http.StatusInternalServerError, domain.ErrLibListFailed)
			return
		}
		type managedLibrary struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			OwnerID        string `json:"owner_id"`
			Path           string `json:"path,omitempty"`
			TrackCount     int    `json:"track_count"`
			LastScanErrors int    `json:"last_scan_errors"`
			CanScan        bool   `json:"can_scan"`
		}
		result := make([]managedLibrary, 0, len(libraries))
		for _, lib := range libraries {
			role := roles[lib.ID]
			if lib.OwnerID == userID {
				role = middleware.RoleOwner
			}
			item := managedLibrary{ID: lib.ID, Name: lib.Name, OwnerID: lib.OwnerID,
				TrackCount: lib.TrackCount, LastScanErrors: lib.LastScanErrors,
				CanScan: middleware.RoleAllows(role, middleware.RoleContributor)}
			if middleware.RoleAllows(role, middleware.RoleViewer) {
				item.Path = lib.Path
			}
			result = append(result, item)
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, result)
		return
	}

	writeJSON(w, http.StatusOK, libraries)
}

func (h *LibraryHandler) Get(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	libID := mux.Vars(r)["id"]

	if !h.perm.IsMember(r.Context(), libID, userID) {
		writeCodedError(w, http.StatusForbidden, domain.ErrLibAccessDenied)
		return
	}

	lib, _ := h.libraryRepo.FindByID(r.Context(), libID)
	writeJSON(w, http.StatusOK, lib)
}

func (h *LibraryHandler) Delete(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	libID := mux.Vars(r)["id"]

	if !h.perm.IsOwner(r.Context(), libID, userID) {
		writeCodedError(w, http.StatusForbidden, domain.ErrLibNotOwner)
		return
	}

	// Stop a running scan before tearing the library down. The delete mark makes
	// StartScan reject the library while teardown runs, and the wait is bounded
	// by the request context / scanCancelWait. If it does not stop, abort rather
	// than racing directory removal (and DB writes) against a still-running scan.
	if h.scanner != nil {
		if !h.scanner.BeginLibraryDelete(libID) {
			writeCodedError(w, http.StatusConflict, domain.ErrLibScanBusy)
			return
		}
		defer h.scanner.EndLibraryDelete(libID)
		if !h.scanner.CancelScan(r.Context(), libID) {
			writeCodedError(w, http.StatusConflict, domain.ErrLibScanBusy)
			return
		}
	}

	h.db.ExecContext(r.Context(),
		`UPDATE jukeboxes SET
			queue = COALESCE(
				(SELECT jsonb_agg(elem) FROM jsonb_array_elements_text(queue) AS elem
				 WHERE elem NOT IN (SELECT id FROM tracks WHERE library_id = $1)),
				'[]'::jsonb
			),
			queue_idx = 0,
			shuffle_order = '[]'::jsonb,
			shuffle_idx = 0`, libID)

	h.db.ExecContext(r.Context(),
		`UPDATE user_settings SET value =
			jsonb_set(value::jsonb, '{track_ids}',
				COALESCE(
					(SELECT jsonb_agg(elem) FROM jsonb_array_elements_text((value::jsonb -> 'track_ids')) AS elem
					 WHERE elem NOT IN (SELECT id FROM tracks WHERE library_id = $1)),
					'[]'::jsonb
				)
			)::text
		WHERE key = 'player_queue'`, libID)

	h.db.ExecContext(r.Context(),
		`UPDATE playlists SET track_ids = (
			SELECT COALESCE(jsonb_agg(elem), '[]'::jsonb)
			FROM jsonb_array_elements_text(track_ids) AS elem
			WHERE elem NOT IN (SELECT id FROM tracks WHERE library_id = $1)
		) WHERE track_ids ?| ARRAY(SELECT id FROM tracks WHERE library_id = $1)`, libID)

	libTrackIDs := map[string]bool{}
	rows, err := h.db.QueryContext(r.Context(), "SELECT id FROM tracks WHERE library_id = $1", libID)
	if err == nil {
		for rows.Next() {
			var tid string
			rows.Scan(&tid)
			libTrackIDs[tid] = true
		}
		rows.Close()
	}

	h.manager.ForEach(func(_ string, eng *player.Engine) {
		status := eng.Status()
		var newQueue []string
		for _, tid := range status.Queue {
			if !libTrackIDs[tid] {
				newQueue = append(newQueue, tid)
			}
		}
		if len(newQueue) != len(status.Queue) {
			if len(newQueue) == 0 {
				eng.ClearQueue()
			} else {
				eng.SetQueue(newQueue)
				if status.Track != nil && libTrackIDs[status.Track.ID] {
					eng.Next()
				}
			}
		}
	})

	if err := func() error {
		unlock, err := lyrics.NewStore(h.lyricsDir).LockLibrary(r.Context(), libID)
		if err != nil {
			return err
		}
		defer unlock()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := h.libraryRepo.Delete(ctx, libID); err != nil {
			return err
		}
		if libID != "" {
			if err := os.RemoveAll(filepath.Join(h.lyricsDir, libID)); err != nil {
				logger.Error("[library] lyrics cleanup for %s failed: %v", libID, err)
			}
		}
		return nil
	}(); err != nil {
		logger.Error("[library] delete %s failed: %v", libID, err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLibDeleteFailed)
		return
	}

	// Remove covers of albums that no longer have any track. Only prune the
	// album row when its cover cleanup succeeded; otherwise the images row
	// and files would be orphaned forever (mirrors the scanner path).
	// Favorites are only removed for albums that were actually pruned.
	orphanAlbums := h.orphanAlbumIDs(r.Context())
	var prunedAlbumIDs []string
	for _, id := range orphanAlbums {
		if err := h.covers.DeleteAlbumCovers(r.Context(), id); err != nil {
			logger.Info("[library] delete album covers for %s: %v (album row kept)", id, err)
			continue
		}
		if _, err := h.db.ExecContext(r.Context(), `DELETE FROM albums WHERE id = $1`, id); err != nil {
			logger.Info("[library] delete album row %s: %v (cover already removed)", id, err)
			continue
		}
		prunedAlbumIDs = append(prunedAlbumIDs, id)
	}
	if len(prunedAlbumIDs) > 0 {
		h.db.ExecContext(r.Context(),
			`DELETE FROM favorites WHERE item_type = 'album' AND item_id = ANY($1)`, pq.Array(prunedAlbumIDs))
	}
	h.db.ExecContext(r.Context(),
		`DELETE FROM favorites WHERE item_type = 'artist' AND item_id NOT IN (SELECT DISTINCT artist_id FROM track_artists)`)
	h.db.ExecContext(r.Context(),
		`DELETE FROM artists WHERE id NOT IN (SELECT DISTINCT artist_id FROM track_artists)`)

	if libID != "" {
		os.RemoveAll(filepath.Join(h.imagesDir, libID))
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// orphanAlbumIDs returns the ids of albums that are not referenced by any
// track. Called while a library's tracks have already been removed.
func (h *LibraryHandler) orphanAlbumIDs(ctx context.Context) []string {
	rows, err := h.db.QueryContext(ctx,
		`SELECT id FROM albums WHERE id NOT IN (SELECT DISTINCT album_id FROM track_albums)`)
	if err != nil {
		logger.Error("[library] orphan album query error: %v", err)
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			logger.Error("[library] orphan album scan error: %v", err)
			continue
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		logger.Error("[library] orphan album iteration error: %v", err)
	}
	return ids
}

func (h *LibraryHandler) AddMember(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	libID := mux.Vars(r)["id"]

	if !h.perm.IsOwner(r.Context(), libID, userID) {
		writeCodedError(w, http.StatusForbidden, domain.ErrLibNotOwner)
		return
	}

	var req addMemberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}

	if req.Role == "" {
		req.Role = "viewer"
	}
	validRoles := map[string]bool{"admin": true, "contributor": true, "viewer": true}
	if !validRoles[req.Role] {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLibInvalidRole)
		return
	}

	member := &domain.LibraryMember{
		LibraryID: libID,
		UserID:    req.UserID,
		Role:      req.Role,
		JoinedAt:  time.Now(),
	}
	release := beginMembershipEdit(w, h.scanner, libID)
	if release == nil {
		return
	}
	defer release()

	if err := h.libraryRepo.AddMember(r.Context(), member); err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLibAddMemberFailed)
		return
	}

	writeJSON(w, http.StatusCreated, member)
}

func (h *LibraryHandler) RemoveMember(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	libID := mux.Vars(r)["id"]
	targetID := mux.Vars(r)["userId"]

	if !h.perm.IsOwner(r.Context(), libID, userID) {
		writeCodedError(w, http.StatusForbidden, domain.ErrLibNotOwner)
		return
	}

	lib, _ := h.libraryRepo.FindByID(r.Context(), libID)
	if lib != nil && targetID == lib.OwnerID {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLibCannotRemoveOwner)
		return
	}

	release := beginMembershipEdit(w, h.scanner, libID)
	if release == nil {
		return
	}
	defer release()
	if err := h.libraryRepo.RemoveMember(r.Context(), libID, targetID); err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLibRemoveMemberFailed)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (h *LibraryHandler) UpdateMemberRole(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	libID := mux.Vars(r)["id"]
	targetID := mux.Vars(r)["userId"]

	if !h.perm.IsOwner(r.Context(), libID, userID) {
		writeCodedError(w, http.StatusForbidden, domain.ErrLibNotOwner)
		return
	}

	lib, _ := h.libraryRepo.FindByID(r.Context(), libID)
	if lib != nil && targetID == lib.OwnerID {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLibChangeOwnerRole)
		return
	}

	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	validRoles := map[string]bool{"admin": true, "contributor": true, "viewer": true}
	if !validRoles[req.Role] {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLibInvalidRole)
		return
	}

	release := beginMembershipEdit(w, h.scanner, libID)
	if release == nil {
		return
	}
	defer release()
	if err := h.libraryRepo.UpdateMemberRole(r.Context(), libID, targetID, req.Role); err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLibUpdateRoleFailed)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (h *LibraryHandler) ListMembers(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	libID := mux.Vars(r)["id"]

	if !h.perm.IsMember(r.Context(), libID, userID) {
		writeCodedError(w, http.StatusForbidden, domain.ErrLibAccessDenied)
		return
	}

	members, err := h.libraryRepo.GetMembers(r.Context(), libID)
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLibListMembersFailed)
		return
	}
	if members == nil {
		members = []domain.LibraryMember{}
	}

	writeJSON(w, http.StatusOK, members)
}
