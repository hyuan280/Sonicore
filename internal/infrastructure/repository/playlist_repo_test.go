package repository

import (
	"context"
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sonicore/server/internal/core/domain"
)

func testPlaylist() *domain.Playlist {
	now := time.Date(2024, 4, 1, 15, 30, 0, 0, time.UTC)
	return &domain.Playlist{
		ID:        "pl-001",
		Name:      "Road Trip",
		OwnerID:   "u-001",
		IsPublic:  true,
		TrackIDs:  []string{"t-001", "t-002"},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func TestPlaylistRepoCreate(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewPlaylistRepo(db)
	p := testPlaylist()

	trackIDs, _ := json.Marshal(p.TrackIDs)
	expectPlaylistNameWrite(mock, p, "")
	mock.ExpectQuery(`SELECT count\(\*\) FILTER .*ORDER BY id FOR NO KEY UPDATE`).
		WithArgs(`{"t-001","t-002"}`, `{"t-001","t-002"}`, p.OwnerID).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO playlists (id, name, owner_id, is_public, track_ids, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`)).
		WithArgs(p.ID, p.Name, p.OwnerID, p.IsPublic, string(trackIDs), p.CreatedAt, p.UpdatedAt).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(`INSERT INTO track_events`).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	require.NoError(t, repo.Create(context.Background(), p))
	require.NoError(t, mock.ExpectationsWereMet())
}

func expectPlaylistNameWrite(mock sqlmock.Sqlmock, p *domain.Playlist, excludeID string) {
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM users .* FOR NO KEY UPDATE`).WithArgs(p.OwnerID).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(p.OwnerID))
	mock.ExpectQuery(`SELECT EXISTS .* FROM playlists WHERE owner_id`).WithArgs(p.OwnerID, p.Name, excludeID).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
}

func TestPlaylistRepoFindByID(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewPlaylistRepo(db)
	p := testPlaylist()

	trackIDs, _ := json.Marshal(p.TrackIDs)
	rows := sqlmock.NewRows([]string{"id", "name", "owner_id", "is_public", "track_ids", "created_at", "updated_at"}).
		AddRow(p.ID, p.Name, p.OwnerID, p.IsPublic, trackIDs, p.CreatedAt, p.UpdatedAt)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM playlists WHERE id = $1`)).
		WithArgs("pl-001").
		WillReturnRows(rows)

	got, err := repo.FindByID(context.Background(), "pl-001")
	require.NoError(t, err)
	assert.Equal(t, p, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPlaylistRepoFindByIDNullTrackIDs(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewPlaylistRepo(db)

	rows := sqlmock.NewRows([]string{"id", "name", "owner_id", "is_public", "track_ids", "created_at", "updated_at"}).
		AddRow("pl-001", "Empty", "u-001", false, nil, time.Now(), time.Now())

	mock.ExpectQuery(regexp.QuoteMeta(`FROM playlists WHERE id = $1`)).
		WithArgs("pl-001").
		WillReturnRows(rows)

	got, err := repo.FindByID(context.Background(), "pl-001")
	require.NoError(t, err)
	assert.Nil(t, got.TrackIDs)
}

func TestPlaylistRepoFindByUserID(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewPlaylistRepo(db)
	p1, p2 := testPlaylist(), testPlaylist()
	p2.ID, p2.Name = "pl-002", "Gym Mix"

	trackIDs, _ := json.Marshal(p1.TrackIDs)
	rows := sqlmock.NewRows([]string{"id", "name", "owner_id", "is_public", "track_ids", "created_at", "updated_at"}).
		AddRow(p1.ID, p1.Name, p1.OwnerID, p1.IsPublic, trackIDs, p1.CreatedAt, p1.UpdatedAt).
		AddRow(p2.ID, p2.Name, p2.OwnerID, p2.IsPublic, trackIDs, p2.CreatedAt, p2.UpdatedAt)

	mock.ExpectQuery(regexp.QuoteMeta(`FROM playlists WHERE owner_id = $1 ORDER BY name`)).
		WithArgs("u-001").
		WillReturnRows(rows)

	got, err := repo.FindByUserID(context.Background(), "u-001")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, []string{"t-001", "t-002"}, got[0].TrackIDs)
}

func TestPlaylistRepoUpdatePublicPreservesNameAndTracks(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewPlaylistRepo(db)
	p := testPlaylist()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT track_ids FROM playlists .* FOR UPDATE`).WithArgs(p.ID, p.OwnerID).
		WillReturnRows(sqlmock.NewRows([]string{"track_ids"}).AddRow(`["t-001"]`))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE playlists SET name = COALESCE($1, name), is_public = COALESCE($2, is_public), updated_at = NOW() WHERE id = $3`)).
		WithArgs(nil, false, p.ID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	public := false
	_, err := repo.UpdateOwned(context.Background(), p.ID, p.OwnerID, PlaylistChanges{IsPublic: &public})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPlaylistRepoDelete(t *testing.T) {
	db, mock := newMockDB(t)
	repo := NewPlaylistRepo(db)

	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM playlists WHERE id = $1`)).
		WithArgs("pl-001").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, repo.Delete(context.Background(), "pl-001"))
	require.NoError(t, mock.ExpectationsWereMet())
}
