package scanner

import (
	"context"
	"database/sql"
	"errors"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/metadata"
	"github.com/sonicore/server/internal/infrastructure/repository"
	"github.com/sonicore/server/pkg/utils"
)

func (e *Engine) findOrCreateArtist(ctx context.Context, name string, enrichment *metadata.EnrichmentResult) (*domain.Artist, error) {
	return findOrCreateArtist(ctx, e.entities, e.artistRepo, name, enrichment)
}

// findOrCreateArtist resolves an artist through the shared cross-source
// lookup chain (primary ID → alias → normalized name) and backfills
// enrichment fields (external id, country) on an existing record. Artists are
// global across libraries (the resolver and the artists table have no library
// dimension), matching KNOWN_ISSUES #5 where cross-library merging is not
// implemented.
func findOrCreateArtist(ctx context.Context, er *metadata.EntityResolver, artistRepo *repository.ArtistRepo, name string, enrichment *metadata.EnrichmentResult) (*domain.Artist, error) {
	source := ""
	externalID := ""
	if enrichment != nil {
		source = enrichment.Source
		externalID = enrichment.ArtistExternalID
	}

	artist, err := er.FindOrCreateArtist(ctx, source, externalID, name, artistCountry(enrichment))
	if err != nil {
		return nil, err
	}

	if enrichment != nil {
		// Snapshot the pre-backfill values so a failed write rolls the
		// in-memory artist back to the persisted state (matching the album
		// backfill and the mergeArtistID convention).
		oldName, oldSortName, oldCountry := artist.Name, artist.SortName, artist.Country
		updated := false
		if (artist.Name == "" || artist.Name == "Unknown Artist") && enrichment.Artist != "" {
			artist.Name = enrichment.Artist
			artist.SortName = enrichment.Artist
			updated = true
		}
		if artist.Country == "" && enrichment.ArtistCountry != "" {
			artist.Country = enrichment.ArtistCountry
			updated = true
		}
		if updated {
			// Same best-effort semantics as the album backfill: a transient
			// write failure must not drop the track creation upstream (a
			// failed main performer would leave primaryPerformerID empty),
			// so log, roll back and return the artist.
			if err := artistRepo.Update(ctx, artist); err != nil {
				artist.Name, artist.SortName, artist.Country = oldName, oldSortName, oldCountry
				logger.Error("[scan] artist backfill update error: %v", err)
			}
		}
	}
	return artist, nil
}

// prepareAlbum resolves the target without changing any existing shared album.
func (e *Engine) prepareAlbum(ctx context.Context, title, artistID string, year int, genre string, enrichment *metadata.EnrichmentResult) (*domain.Album, *metadata.EnrichmentResult, error) {
	source := ""
	externalID := ""
	country := ""
	platformMatches := enrichment != nil && albumTitlesMatch(title, enrichment.Album)
	if platformMatches {
		source = enrichment.Source
		externalID = enrichment.AlbumExternalID
		country = enrichment.AlbumCountry
		if externalID != "" {
			matched, err := e.entities.FindAlbumByPlatformID(ctx, source, externalID)
			if err != nil {
				return nil, nil, err
			}
			if matched != nil {
				if matched.ArtistID == artistID && albumTitlesMatch(title, matched.Title) {
					return matched, enrichment, nil
				}
				platformMatches = false
				source, externalID, country = "", "", ""
			}
		}
	}

	effYear, effGenre := year, genre
	if enrichment != nil {
		userAlbumMatches := !enrichment.UserAlbum || albumTitlesMatch(title, enrichment.Album)
		if enrichment.Year != 0 && ((enrichment.UserYear && userAlbumMatches) || (!enrichment.UserYear && platformMatches && effYear == 0)) {
			effYear = enrichment.Year
		}
		if enrichment.Genre != "" && ((enrichment.UserGenre && userAlbumMatches) || (!enrichment.UserGenre && platformMatches && effGenre == "")) {
			effGenre = enrichment.Genre
		}
	}

	album, err := e.entities.PrepareAlbumByTitle(ctx, source, externalID, title, artistID, effYear, effGenre, country)
	if enrichment != nil && !platformMatches {
		// Do not reattach a rejected platform ID (or its release metadata)
		// during the post-commit update. Keep explicit user corrections.
		correction := *enrichment
		correction.AlbumExternalID, correction.AlbumCountry = "", ""
		if !correction.UserYear {
			correction.Year = 0
		}
		if !correction.UserGenre {
			correction.Genre = ""
		}
		return album, &correction, err
	}
	return album, enrichment, err
}

func albumTitlesMatch(a, b string) bool {
	return a != "" && b != "" && utils.NormalizeName(a) == utils.NormalizeName(b)
}

// enrichCommittedAlbum locks and re-reads the shared album. The target must
// still be linked to the track after the scanner's track write has committed.
func (e *Engine) enrichCommittedAlbum(ctx context.Context, trackID, albumID string, enrichment *metadata.EnrichmentResult, resolved, overwrite bool) error {
	if albumID == "" || enrichment == nil {
		return nil
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := repository.LockAlbumsForUpdate(ctx, tx, []string{albumID}); err != nil {
		return err
	}
	var linked, soleAlbum bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(bool_or(album_id = $2), false), count(*) = 1
		FROM track_albums WHERE track_id = $1`, trackID, albumID).Scan(&linked, &soleAlbum); err != nil || !linked {
		return err
	}
	albums := e.albumRepo.WithTx(tx)
	album, err := albums.FindByID(ctx, albumID)
	if err != nil {
		return err
	}
	if applyAlbumEnrichment(album, enrichment, resolved, soleAlbum, overwrite) {
		if err := albums.Update(ctx, album); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func applyAlbumEnrichment(album *domain.Album, enrichment *metadata.EnrichmentResult, resolved, soleAlbum, overwrite bool) bool {
	source, id := enrichment.Source, enrichment.AlbumExternalID
	knownID := album.ExternalIDs[source]
	if album.MetadataSource == source && album.ExternalID != "" {
		knownID = album.ExternalID
	}
	conflict := source != "" && id != "" && knownID != "" && knownID != id
	titleMatches := albumTitlesMatch(enrichment.Album, album.Title)
	exact := source != "" && id != "" && knownID == id
	// A text-resolved album can receive missing fields, but an unrelated
	// network candidate cannot enrich a retained link or rename a placeholder.
	backfill := !conflict && (exact || (titleMatches && album.Title != domain.UnknownAlbumName && (resolved || (soleAlbum && album.ExternalID == ""))))
	// Only an album explicitly selected by the user can constrain their corrections.
	userFields := soleAlbum && (!enrichment.UserAlbum || titleMatches)
	changed := false
	if backfill && source != "" && id != "" && knownID == "" {
		if album.ExternalID == "" {
			album.MetadataSource, album.ExternalID = source, id
		} else {
			if album.ExternalIDs == nil {
				album.ExternalIDs = make(map[string]string)
			}
			album.ExternalIDs[source] = id
		}
		changed = true
	}
	if enrichment.Year != 0 && enrichment.Year != album.Year &&
		((userFields && enrichment.UserYear) || (!enrichment.UserYear && backfill && (album.Year == 0 || (exact && overwrite)))) {
		album.Year = enrichment.Year
		changed = true
	}
	if enrichment.Genre != "" && enrichment.Genre != album.Genre &&
		((userFields && enrichment.UserGenre) || (!enrichment.UserGenre && backfill && (album.Genre == "" || (exact && overwrite)))) {
		album.Genre = enrichment.Genre
		changed = true
	}
	if backfill && enrichment.AlbumCountry != "" && enrichment.AlbumCountry != album.Country && (album.Country == "" || (exact && overwrite)) {
		album.Country = enrichment.AlbumCountry
		changed = true
	}
	return changed
}

// finishTrackAlbumAndCover runs only once the track and its links are saved.
// Read the committed links before using a candidate album for either write.
func (e *Engine) finishTrackAlbumAndCover(ctx context.Context, track *domain.Track, links []*domain.TrackAlbum, enrichment *metadata.EnrichmentResult, resolved, overwrite bool, coverURL string, identified, embeddedCover, restoreCover bool, stats *ScanStats) {
	var album *domain.Album
	if len(links) != 0 {
		albumID := links[0].AlbumID
		if err := e.enrichCommittedAlbum(ctx, track.ID, albumID, enrichment, resolved, overwrite); err != nil {
			stats.Errors = append(stats.Errors, "album enrichment error for "+track.FilePath+": "+err.Error())
		}
		var err error
		album, err = e.albumRepo.FindByTrackLink(ctx, track.ID, albumID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			logger.Error("[scan] read committed album for %s: %v", track.FilePath, err)
		}
	}

	imported := false
	if track.CoverImageID == nil && coverURL != "" {
		if err := e.covers.ImportTrackCoverURL(ctx, track.LibraryID, track, nil, coverURL); err != nil {
			logger.Error("[scan] cover import error for %s: %v", track.FilePath, err)
			restoreCover = true
		} else {
			imported = true
		}
	}
	if !imported && restoreCover && (identified || embeddedCover) {
		if err := e.covers.EnsureScannedTrackCover(ctx, track.LibraryID, track, album, identified); err != nil {
			logger.Error("[scan] cover ensure error for %s: %v", track.FilePath, err)
		} else {
			imported = true
		}
	}
	if imported {
		stats.CoversExtracted++
	}
	if album != nil && album.CoverImageID == nil {
		if err := e.covers.BackfillScannedAlbumCover(ctx, track.ID, album.ID); err != nil {
			logger.Error("[scan] album cover backfill error for %s: %v", track.FilePath, err)
		}
	}
}

func artistCountry(enrichment *metadata.EnrichmentResult) string {
	if enrichment != nil {
		return enrichment.ArtistCountry
	}
	return ""
}
