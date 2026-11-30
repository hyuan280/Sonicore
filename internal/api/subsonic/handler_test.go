package subsonic

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/auth"
)

func TestBearerAuthorizationUsesValidatedUserSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stateError error
		want       string
	}{
		{"regular user cannot stream", nil, `"code":50`},
		{"database unavailable", sql.ErrConnDone, `"code":0`},
		{"user missing", sql.ErrNoRows, `"code":40`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			jwt := auth.NewJWTService("test-secret", "1h")
			token, err := jwt.Generate("u-001", "alice", domain.RoleUser, 1)
			require.NoError(t, err)
			query := mock.ExpectQuery(regexp.QuoteMeta(`SELECT id, username, email, role, auth_version FROM users WHERE id=$1`)).WithArgs("u-001")
			if tc.stateError == nil {
				query.WillReturnRows(sqlmock.NewRows([]string{"id", "username", "email", "role", "auth_version"}).
					AddRow("u-001", "alice", "a@example.test", "user", 1))
			} else {
				query.WillReturnError(tc.stateError)
			}
			req := httptest.NewRequest(http.MethodGet, "/rest/stream.view?f=json", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			NewHandler(db, jwt, nil, nil, nil).ServeHTTP(rec, req)
			require.Contains(t, rec.Body.String(), tc.want)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUpdateUserReportsFailureForCombinedProfileAndRoleWrite(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	jwt := auth.NewJWTService("test-secret", "1h")
	token, err := jwt.Generate("root", "root", domain.RoleSuperAdmin, 1)
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id, username, email, role, auth_version FROM users WHERE id=$1`)).
		WithArgs("root").WillReturnRows(sqlmock.NewRows([]string{"id", "username", "email", "role", "auth_version"}).
		AddRow("root", "root", "root@example.test", "super_admin", 1))
	mock.ExpectQuery(regexp.QuoteMeta(`FROM users WHERE username = $1`)).WithArgs("alice").
		WillReturnRows(sqlmock.NewRows([]string{"id", "username", "email", "password_hash", "role", "avatar_format", "created_at", "updated_at"}).
			AddRow("u-001", "alice", "a@example.test", "hash", "user", "", time.Now(), time.Now()))
	mock.ExpectExec(`UPDATE users SET email=.*role=.*auth_version=auth_version\+CASE`).
		WithArgs("u-001", "root@example.test", "admin", "super_admin").WillReturnError(sql.ErrConnDone)
	req := httptest.NewRequest(http.MethodGet, "/rest/updateUser.view?f=json&username=alice&email=root%40example.test&admin=true", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	NewHandler(db, jwt, nil, nil, nil).ServeHTTP(rec, req)
	require.Contains(t, rec.Body.String(), `"status":"failed"`)
	require.NoError(t, mock.ExpectationsWereMet())
}
