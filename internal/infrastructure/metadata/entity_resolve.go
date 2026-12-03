package metadata

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/repository"
	"github.com/sonicore/server/pkg/utils"
)

// EntityResolver centralizes the cross-source lookup/merge chain for artists
// and albums, shared by the scanner and the metadata handlers. It is the
// single place that knows how external IDs and names map onto the entity
// tables (metadata_source + external_id primary, external_ids aliases,
// normalized name fallback).
type EntityResolver struct {
	artists       *repository.ArtistRepo
	albums        *repository.AlbumRepo
	transactional bool
}

func NewEntityResolver(db *sql.DB) *EntityResolver {
	return &EntityResolver{
		artists: repository.NewArtistRepo(db),
		albums:  repository.NewAlbumRepo(db),
	}
}

func (e *EntityResolver) WithTx(tx *sql.Tx) *EntityResolver {
	return &EntityResolver{artists: e.artists.WithTx(tx), albums: e.albums.WithTx(tx), transactional: true}
}

// FindArtist resolves an artist through the lookup chain:
//  1. primary ID (metadata_source + external_id)
//  2. external_ids alias reverse lookup
//  3. normalized name — on a hit the incoming (source, externalID) pair is
//     merged into the existing record as an alias (or primary ID when the
//     source matches and the primary ID is empty)
//
// Returns nil when no record matches. A name that normalizes to empty never
// matches.
func (e *EntityResolver) FindArtist(ctx context.Context, source, externalID, name string) (*domain.Artist, error) {
	if externalID != "" {
		if a, err := e.artists.FindBySourceAndID(ctx, source, externalID); err == nil {
			return a, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if a, err := e.artists.FindByExternalID(ctx, source, externalID); err == nil {
			return a, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	if name == "" {
		return nil, nil
	}
	a, err := e.artists.FindByNameNormalized(ctx, name)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		return nil, nil
	}
	if err := mergeArtistID(ctx, e.artists, a, source, externalID); err != nil {
		if e.transactional {
			return nil, err
		}
		logger.Error("[metadata] merge artist id error: %v", err)
	}
	return a, nil
}

// FindOrCreateArtist resolves like FindArtist and creates a new record when
// nothing matched. The new record is stored under the given source with the
// external ID as its primary identifier, prefilling the country so a brand-new
// artist is created with its final values (avoiding an INSERT followed by an
// UPDATE from the scanner's backfill, which then only serves existing rows).
func (e *EntityResolver) FindOrCreateArtist(ctx context.Context, source, externalID, name, country string) (*domain.Artist, error) {
	// Apply the placeholder before lookup so an existing "Unknown Artist"
	// row is found by its normalized name and reused instead of creating one
	// row per call.
	if name == "" {
		name = "Unknown Artist"
	}
	a, err := e.FindArtist(ctx, source, externalID, name)
	if err != nil || a != nil {
		return a, err
	}
	now := time.Now()
	a = &domain.Artist{
		ID:             domain.NewID(),
		Name:           name,
		SortName:       name,
		ExternalID:     externalID,
		MetadataSource: source,
		Country:        country,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := e.artists.BatchCreate(ctx, []domain.Artist{*a}); err != nil {
		return nil, err
	}
	return a, nil
}

// FindAlbum resolves an album through the lookup chain:
//  1. primary ID (metadata_source + external_id)
//  2. external_ids alias reverse lookup
//  3. normalized title within the owning artist
//
// Returns nil when no record matches.
func (e *EntityResolver) FindAlbum(ctx context.Context, source, externalID, title, artistID string) (*domain.Album, error) {
	return e.findAlbum(ctx, source, externalID, title, artistID, true)
}

func (e *EntityResolver) findAlbum(ctx context.Context, source, externalID, title, artistID string, mergeID bool) (*domain.Album, error) {
	if externalID != "" {
		if a, err := e.FindAlbumByPlatformID(ctx, source, externalID); a != nil || err != nil {
			return a, err
		}
	}
	return e.findAlbumByTitle(ctx, source, externalID, title, artistID, mergeID)
}

// FindAlbumByPlatformID looks up a primary ID or alias without changing the album.
func (e *EntityResolver) FindAlbumByPlatformID(ctx context.Context, source, externalID string) (*domain.Album, error) {
	a, err := e.albums.FindBySourceAndID(ctx, source, externalID)
	if errors.Is(err, sql.ErrNoRows) {
		a, err = e.albums.FindByExternalID(ctx, source, externalID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

func (e *EntityResolver) findAlbumByTitle(ctx context.Context, source, externalID, title, artistID string, mergeID bool) (*domain.Album, error) {
	if title == "" || artistID == "" {
		return nil, nil
	}
	a, err := e.albums.FindByTitleNormalizedAndArtist(ctx, title, artistID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		return nil, nil
	}
	if externalID != "" {
		namespace := source
		if namespace == "" {
			namespace = utils.DefaultSource
		}
		if (a.MetadataSource == namespace && a.ExternalID != "" && a.ExternalID != externalID) ||
			(a.ExternalIDs[namespace] != "" && a.ExternalIDs[namespace] != externalID) {
			return nil, nil
		}
	}
	if !mergeID {
		return a, nil
	}
	if err := mergeAlbumID(ctx, e.albums, a, source, externalID); err != nil {
		if e.transactional {
			return nil, err
		}
		logger.Error("[metadata] merge album id error: %v", err)
	}
	return a, nil
}

// FindOrCreateAlbum resolves like FindAlbum and creates a new record when
// nothing matched.
func (e *EntityResolver) FindOrCreateAlbum(ctx context.Context, source, externalID, title, artistID string, year int, genre, country string) (*domain.Album, error) {
	return e.findOrCreateAlbum(ctx, source, externalID, title, artistID, year, genre, country, true)
}

// PrepareAlbumForSave resolves an existing album without updating it. New
// albums can be inserted before locking because their IDs are not yet shared.
func (e *EntityResolver) PrepareAlbumForSave(ctx context.Context, source, externalID, title, artistID string, year int, genre, country string) (*domain.Album, error) {
	return e.findOrCreateAlbum(ctx, source, externalID, title, artistID, year, genre, country, false)
}

// PrepareAlbumByTitle is used once a scanner has checked any platform ID match.
func (e *EntityResolver) PrepareAlbumByTitle(ctx context.Context, source, externalID, title, artistID string, year int, genre, country string) (*domain.Album, error) {
	if title == "" {
		title = domain.UnknownAlbumName
	}
	if a, err := e.findAlbumByTitle(ctx, source, externalID, title, artistID, false); a != nil || err != nil {
		return a, err
	}
	return e.createAlbum(ctx, source, externalID, title, artistID, year, genre, country)
}

// AttachAlbumIDForSave applies a resolved alias after the caller locks the albums.
func (e *EntityResolver) AttachAlbumIDForSave(ctx context.Context, album *domain.Album, source, externalID string) error {
	return mergeAlbumID(ctx, e.albums, album, source, externalID)
}

func (e *EntityResolver) findOrCreateAlbum(ctx context.Context, source, externalID, title, artistID string, year int, genre, country string, mergeID bool) (*domain.Album, error) {
	// Apply the placeholder before lookup so existing "Unknown Album" rows
	// are reused instead of creating one per track.
	if title == "" {
		title = "Unknown Album"
	}
	a, err := e.findAlbum(ctx, source, externalID, title, artistID, mergeID)
	if err != nil || a != nil {
		return a, err
	}
	return e.createAlbum(ctx, source, externalID, title, artistID, year, genre, country)
}

func (e *EntityResolver) createAlbum(ctx context.Context, source, externalID, title, artistID string, year int, genre, country string) (*domain.Album, error) {
	now := time.Now()
	a := &domain.Album{
		ID:             domain.NewID(),
		Title:          title,
		ArtistID:       artistID,
		ExternalID:     externalID,
		MetadataSource: source,
		Year:           year,
		Genre:          genre,
		Country:        country,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := e.albums.BatchCreate(ctx, []domain.Album{*a}); err != nil {
		return nil, err
	}
	return a, nil
}

// mergeArtistID records (source, externalID) on an existing artist: as an
// alias when the source differs, as the primary ID when the source matches
// and the primary ID is still empty. On a failed update the in-memory
// mutation is reverted so the returned entity always reflects persisted
// state.
func mergeArtistID(ctx context.Context, repo *repository.ArtistRepo, a *domain.Artist, source, externalID string) error {
	if externalID == "" {
		return nil
	}
	if source == "" {
		source = utils.DefaultSource
	}
	changed := false
	if a.MetadataSource == source {
		if a.ExternalID == "" {
			a.ExternalID = externalID
			changed = true
		}
	} else {
		if a.ExternalIDs == nil {
			a.ExternalIDs = map[string]string{source: externalID}
			changed = true
		} else if _, ok := a.ExternalIDs[source]; !ok {
			a.ExternalIDs[source] = externalID
			changed = true
		}
	}
	if changed {
		if err := repo.Update(ctx, a); err != nil {
			if a.MetadataSource == source {
				a.ExternalID = ""
			} else if a.ExternalIDs != nil {
				delete(a.ExternalIDs, source)
			}
			return err
		}
	}
	return nil
}

// mergeAlbumID records (source, externalID) on an existing album, same
// semantics as mergeArtistID.
func mergeAlbumID(ctx context.Context, repo *repository.AlbumRepo, a *domain.Album, source, externalID string) error {
	if externalID == "" {
		return nil
	}
	if source == "" {
		source = utils.DefaultSource
	}
	changed := false
	if a.MetadataSource == source {
		if a.ExternalID == "" {
			a.ExternalID = externalID
			changed = true
		}
	} else {
		if a.ExternalIDs == nil {
			a.ExternalIDs = map[string]string{source: externalID}
			changed = true
		} else if _, ok := a.ExternalIDs[source]; !ok {
			a.ExternalIDs[source] = externalID
			changed = true
		}
	}
	if changed {
		if err := repo.Update(ctx, a); err != nil {
			if a.MetadataSource == source {
				a.ExternalID = ""
			} else if a.ExternalIDs != nil {
				delete(a.ExternalIDs, source)
			}
			return err
		}
	}
	return nil
}
