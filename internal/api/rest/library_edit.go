package rest

import (
	"net/http"

	"github.com/sonicore/server/internal/core/domain"
)

type LibraryEditGate interface {
	TryBeginLibraryEdit(libraryID string) (release func(), ok bool)
}

func beginLibraryEdit(w http.ResponseWriter, gate LibraryEditGate, libraryID string) func() {
	if gate == nil {
		return func() {}
	}
	release, ok := gate.TryBeginLibraryEdit(libraryID)
	if !ok {
		writeCodedError(w, http.StatusConflict, domain.ErrLibScanBusy)
		return nil
	}
	return release
}

func beginMembershipEdit(w http.ResponseWriter, gate interface{ TryBeginMembershipEdit(string) (func(), bool) }, libraryID string) func() {
	release, ok := gate.TryBeginMembershipEdit(libraryID)
	if !ok {
		writeCodedError(w, http.StatusConflict, domain.ErrLibScanBusy)
		return nil
	}
	return release
}
