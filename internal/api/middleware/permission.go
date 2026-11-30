package middleware

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/port"
	"github.com/sonicore/server/internal/infrastructure/repository"
)

type rolePerm string

const (
	RoleOwner       = "owner"
	RoleAdmin       = "admin"
	RoleContributor = "contributor"
	RoleViewer      = "viewer"
)

type PermissionChecker struct {
	libRepo *repository.LibraryRepo
}

func NewPermissionChecker(db *sql.DB) *PermissionChecker {
	return &PermissionChecker{
		libRepo: repository.NewLibraryRepo(db),
	}
}

func (pc *PermissionChecker) IsOwner(ctx context.Context, libraryID, userID string) bool {
	lib, err := pc.libRepo.FindByID(ctx, libraryID)
	if err != nil {
		return false
	}
	return lib.OwnerID == userID
}

func (pc *PermissionChecker) HasRole(ctx context.Context, libraryID, userID string, required string) bool {
	role, err := pc.LibraryRole(ctx, libraryID, userID)
	return err == nil && RoleAllows(role, required)
}

func RoleAllows(role, required string) bool {
	return roleWeight(role) > 0 && roleWeight(role) >= roleWeight(required)
}

// CanManageTrackMetadata is a site permission independent of library membership.
func CanManageTrackMetadata(ctx context.Context) bool {
	return GetUserID(ctx) != "" && port.HasPermission(domain.Role(GetUserRole(ctx)), port.PermMetadataEdit)
}

func RequireTrackMetadataPermission(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !CanManageTrackMetadata(r.Context()) {
			writeCodedError(w, http.StatusForbidden, domain.ErrAuthInsufficientPerms)
			return
		}
		next(w, r)
	}
}

func (pc *PermissionChecker) LibraryRole(ctx context.Context, libraryID, userID string) (string, error) {
	library, err := pc.libRepo.FindByID(ctx, libraryID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if library.OwnerID == userID {
		return RoleOwner, nil
	}

	members, err := pc.libRepo.GetMembers(ctx, libraryID)
	if err != nil {
		return "", err
	}

	for _, m := range members {
		if m.UserID == userID {
			return m.Role, nil
		}
	}
	return "", nil
}

func (pc *PermissionChecker) IsMember(ctx context.Context, libraryID, userID string) bool {
	return pc.HasRole(ctx, libraryID, userID, RoleViewer)
}

func roleWeight(r string) int {
	switch r {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleContributor:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

func (pc *PermissionChecker) Middleware(required string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID := GetUserID(r.Context())
			if userID == "" {
				writeCodedError(w, http.StatusUnauthorized, domain.ErrUnauthorized)
				return
			}

			libID := r.URL.Query().Get("library_id")
			if libID == "" {
				next.ServeHTTP(w, r)
				return
			}

			if !pc.HasRole(r.Context(), libID, userID, required) {
				writeCodedError(w, http.StatusForbidden, domain.ErrAuthInsufficientPerms)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
