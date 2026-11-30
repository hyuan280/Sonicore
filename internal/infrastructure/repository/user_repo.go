package repository

import (
	"context"
	"database/sql"

	"github.com/sonicore/server/internal/core/domain"
)

type UserRepo struct {
	db *sql.DB
}

func NewUserRepo(db *sql.DB) *UserRepo {
	return &UserRepo{db: db}
}

func (r *UserRepo) Create(ctx context.Context, user *domain.User) error {
	query := `INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`
	_, err := r.db.ExecContext(ctx, query,
		user.ID, user.Username, user.Email, user.PasswordHash,
		user.Role, user.CreatedAt, user.UpdatedAt)
	return err
}

func (r *UserRepo) Update(ctx context.Context, user *domain.User) error {
	query := `UPDATE users SET username=$2, email=$3, password_hash=$4, updated_at=$5 WHERE id=$1`
	_, err := r.db.ExecContext(ctx, query,
		user.ID, user.Username, user.Email, user.PasswordHash,
		user.UpdatedAt)
	return err
}

func (r *UserRepo) UpdateRole(ctx context.Context, id string, role domain.Role) error {
	_, err := r.db.ExecContext(ctx, `UPDATE users SET role=$2, auth_version=auth_version+1, updated_at=NOW()
		WHERE id=$1 AND role IS DISTINCT FROM $2`, id, role)
	return err
}

func (r *UserRepo) AuthState(ctx context.Context, id string) (domain.Role, int64, error) {
	var role domain.Role
	var version int64
	err := r.db.QueryRowContext(ctx, `SELECT role, auth_version FROM users WHERE id=$1`, id).Scan(&role, &version)
	return role, version, err
}

func (r *UserRepo) FindAuthUser(ctx context.Context, id string) (domain.User, int64, error) {
	var user domain.User
	var version int64
	err := r.db.QueryRowContext(ctx, `SELECT id, username, email, role, auth_version FROM users WHERE id=$1`, id).
		Scan(&user.ID, &user.Username, &user.Email, &user.Role, &version)
	return user, version, err
}

// UpdateProfileAndRole applies the optional changes together. A database
// constraint failure leaves both the role and token version untouched.
func (r *UserRepo) UpdateProfileAndRole(ctx context.Context, id, email string, role domain.Role, actorRole domain.Role) error {
	result, err := r.db.ExecContext(ctx, `UPDATE users SET
		email=COALESCE(NULLIF($2, ''), email), role=COALESCE(NULLIF($3, ''), role),
		auth_version=auth_version+CASE WHEN $3 <> '' AND role IS DISTINCT FROM $3 THEN 1 ELSE 0 END,
		updated_at=NOW()
		WHERE id=$1 AND role <> 'super_admin' AND (role <> 'admin' OR $4 = 'super_admin')`, id, email, role, actorRole)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}

func (r *UserRepo) Count(ctx context.Context) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&count)
	return count, err
}

func (r *UserRepo) ListAll(ctx context.Context) ([]domain.User, error) {
	rows, err := r.db.QueryContext(ctx,
		"SELECT id, username, email, password_hash, role, avatar_format, created_at, updated_at FROM users ORDER BY created_at ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []domain.User
	for rows.Next() {
		var u domain.User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash,
			&u.Role, &u.AvatarFormat, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func scanUser(row interface {
	Scan(dest ...interface{}) error
}) (*domain.User, error) {
	var u domain.User
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash,
		&u.Role, &u.AvatarFormat, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *UserRepo) FindByID(ctx context.Context, id string) (*domain.User, error) {
	row := r.db.QueryRowContext(ctx,
		"SELECT id, username, email, password_hash, role, avatar_format, created_at, updated_at FROM users WHERE id = $1", id)
	return scanUser(row)
}

func (r *UserRepo) FindByUsername(ctx context.Context, username string) (*domain.User, error) {
	row := r.db.QueryRowContext(ctx,
		"SELECT id, username, email, password_hash, role, avatar_format, created_at, updated_at FROM users WHERE username = $1", username)
	return scanUser(row)
}

func (r *UserRepo) FindByEmail(ctx context.Context, email string) (*domain.User, error) {
	row := r.db.QueryRowContext(ctx,
		"SELECT id, username, email, password_hash, role, avatar_format, created_at, updated_at FROM users WHERE email = $1", email)
	return scanUser(row)
}

func (r *UserRepo) FindByRole(ctx context.Context, role domain.Role) ([]domain.User, error) {
	rows, err := r.db.QueryContext(ctx,
		"SELECT id, username, email, password_hash, role, avatar_format, created_at, updated_at FROM users WHERE role = $1 ORDER BY created_at ASC", role)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []domain.User
	for rows.Next() {
		var u domain.User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash,
			&u.Role, &u.AvatarFormat, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (r *UserRepo) Delete(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, "DELETE FROM users WHERE id = $1", id)
	return err
}

// GetAvatar returns the user's stored avatar bytes and image format.
// An empty format means the user has no avatar.
func (r *UserRepo) GetAvatar(ctx context.Context, id string) ([]byte, string, error) {
	var data []byte
	var format string
	err := r.db.QueryRowContext(ctx,
		"SELECT avatar, avatar_format FROM users WHERE id = $1", id).Scan(&data, &format)
	if err != nil {
		return nil, "", err
	}
	return data, format, nil
}

// UpdateAvatar stores the avatar bytes with the given format, or removes
// the avatar when data is nil.
func (r *UserRepo) UpdateAvatar(ctx context.Context, id string, data []byte, format string) error {
	var err error
	if data == nil {
		_, err = r.db.ExecContext(ctx,
			"UPDATE users SET avatar = NULL, avatar_format = '', updated_at = NOW() WHERE id = $1", id)
		return err
	}
	_, err = r.db.ExecContext(ctx,
		"UPDATE users SET avatar = $2, avatar_format = $3, updated_at = NOW() WHERE id = $1",
		id, data, format)
	return err
}
