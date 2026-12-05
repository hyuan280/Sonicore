package rest

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/gorilla/mux"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/service"
	"github.com/sonicore/server/internal/infrastructure/logger"
)

type ScanHandler struct {
	db      *sql.DB
	scanner *service.ScannerService
	perm    *middleware.PermissionChecker
}

func NewScanHandler(db *sql.DB, scanner *service.ScannerService) *ScanHandler {
	return &ScanHandler{
		db:      db,
		scanner: scanner,
		perm:    middleware.NewPermissionChecker(db),
	}
}

func (h *ScanHandler) Start(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	libID := mux.Vars(r)["id"]

	if !h.perm.HasRole(r.Context(), libID, userID, middleware.RoleContributor) {
		writeCodedError(w, http.StatusForbidden, domain.ErrLibNeedContributor)
		return
	}

	mode := r.URL.Query().Get("mode")
	if mode != "overwrite" {
		mode = "missing"
	}

	if err := h.scanner.StartScan(r.Context(), libID, mode); err != nil {
		if errors.Is(err, service.ErrLibraryEditing) || errors.Is(err, service.ErrLibraryDeleting) || errors.Is(err, service.ErrLibraryScanRunning) {
			writeCodedError(w, http.StatusConflict, domain.ErrLibScanBusy)
			return
		}
		logger.Error("[scan] Start failed for library %s: %v", libID, err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]string{"status": "scan started", "mode": mode})
}

func (h *ScanHandler) Status(w http.ResponseWriter, r *http.Request) {
	libID := mux.Vars(r)["id"]
	progress := h.scanner.GetProgress(libID)
	if progress == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"library_id": libID,
			"status":     "idle",
		})
		return
	}
	writeJSON(w, http.StatusOK, progress)
}
