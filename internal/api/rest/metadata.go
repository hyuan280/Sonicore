package rest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/port"
	"github.com/sonicore/server/internal/infrastructure/external/netease"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/metadata"
	"github.com/sonicore/server/internal/infrastructure/repository"
	"github.com/sonicore/server/internal/infrastructure/scanner"
	"github.com/sonicore/server/pkg/utils"
)

type MetadataHandler struct {
	LibraryEdits    LibraryEditGate
	db              *sql.DB
	trackRepo       *repository.TrackRepo
	albumRepo       *repository.AlbumRepo
	artistRepo      *repository.ArtistRepo
	umRepo          *repository.UserMetadataRepo
	settingsRepo    *repository.SettingsRepo
	mbCfg           metadata.MBConfig
	mbClient        *metadata.MBClient
	neteaseProvider *netease.Provider
	neteaseEnabled  bool
	entities        *metadata.EntityResolver
	covers          *metadata.CoverManager
}

func NewMetadataHandler(db *sql.DB, mbCfg metadata.MBConfig, mbClient *metadata.MBClient, neteaseProvider *netease.Provider, neteaseEnabled bool, covers *metadata.CoverManager) *MetadataHandler {
	return &MetadataHandler{
		db:              db,
		trackRepo:       repository.NewTrackRepo(db),
		albumRepo:       repository.NewAlbumRepo(db),
		artistRepo:      repository.NewArtistRepo(db),
		umRepo:          repository.NewUserMetadataRepo(db),
		settingsRepo:    repository.NewSettingsRepo(db),
		mbCfg:           mbCfg,
		mbClient:        mbClient,
		neteaseProvider: neteaseProvider,
		neteaseEnabled:  neteaseEnabled,
		entities:        metadata.NewEntityResolver(db),
		covers:          covers,
	}
}

// mbConfig returns the MB config with DB settings overrides (same logic as scanner service).
func (h *MetadataHandler) mbConfig(ctx context.Context) metadata.MBConfig {
	cfg := h.mbCfg
	// Get returns ("", nil) for missing keys; only override when a value is
	// actually stored. Enabled follows the runtime switch so manual identify
	// (SearchTrack/Identify/Reidentify/Save) stays consistent with the covers
	// and scanner paths.
	if enabled, err := h.settingsRepo.Get(ctx, repository.CategorySource, "musicbrainz.enabled"); err == nil && enabled != "" {
		cfg.Enabled = enabled == "true"
	}
	if url, err := h.settingsRepo.Get(ctx, repository.CategorySource, "musicbrainz.api_url"); err == nil && url != "" {
		cfg.APIURL = url
	}
	if rl, err := h.settingsRepo.Get(ctx, repository.CategorySource, "musicbrainz.rate_limit"); err == nil && rl != "" {
		if n, err := strconv.Atoi(rl); err != nil || n <= 0 {
			logger.Warn("[metadata] invalid musicbrainz rate limit %q", rl)
		} else {
			cfg.RateLimit = n
		}
	}
	// Route every MusicBrainz request through the shared client; its config
	// fields are applied inside NewMBClient (MBConfig.Client).
	cfg.Client = h.mbClient
	return cfg
}

func (h *MetadataHandler) newResolver(ctx context.Context) *metadata.Resolver {
	return metadata.NewResolver(h.mbConfig(ctx))
}

func (h *MetadataHandler) newMBClient(ctx context.Context) *metadata.MBClient {
	return metadata.NewMBClient(h.mbConfig(ctx))
}

// newRegistry assembles the recognition chain from the latest settings.
func (h *MetadataHandler) newRegistry(ctx context.Context) *metadata.Registry {
	sources := h.platformSources(ctx)
	sources = append(sources, metadata.NewUserSource(h.umRepo))
	return metadata.BuildRegistry(sources...)
}

func (h *MetadataHandler) platformSources(ctx context.Context) []port.MetadataSource {
	mbCfg := h.mbConfig(ctx)

	neteaseEnabled := h.neteaseEnabled
	if enabled, err := h.settingsRepo.Get(ctx, repository.CategorySource, "netease.enabled"); err == nil && enabled != "" {
		neteaseEnabled = enabled == "true"
	}
	return []port.MetadataSource{
		metadata.NewMBSource(mbCfg),
		metadata.NewNeteaseSource(h.neteaseProvider, neteaseEnabled && h.neteaseProvider != nil),
	}
}

// lookupEnrichment resolves an external ID through the registry. The caller
// must provide the source that owns the ID; an empty source falls back to the
// default source (user cache) rather than MusicBrainz, so callers that expect
// external identification must pass an explicit source.
func (h *MetadataHandler) lookupEnrichment(ctx context.Context, source, externalID string) (*metadata.EnrichmentResult, error) {
	if source == "" {
		source = utils.DefaultSource
	}
	c, err := h.newRegistry(ctx).Lookup(ctx, source, externalID)
	if err != nil || c == nil {
		return nil, err
	}
	return metadata.CandidateToEnrichment(c), nil
}

func (h *MetadataHandler) beginTrackEdit(w http.ResponseWriter, r *http.Request, trackID string, cacheUserID *string) func() {
	if h.LibraryEdits == nil {
		return func() {}
	}
	var libraryID string
	if trackID != "" {
		var err error
		if cacheUserID != nil {
			err = h.db.QueryRowContext(r.Context(), `SELECT t.library_id, l.owner_id FROM tracks t JOIN libraries l ON l.id=t.library_id WHERE t.id=$1`, trackID).Scan(&libraryID, cacheUserID)
		} else {
			err = h.db.QueryRowContext(r.Context(), `SELECT library_id FROM tracks WHERE id=$1`, trackID).Scan(&libraryID)
		}
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeCodedError(w, http.StatusNotFound, domain.ErrMetaTrackNotFound)
			} else {
				writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
			}
			return nil
		}
	}
	if gate, ok := h.LibraryEdits.(interface {
		TryBeginMetadataEdit(string, string) (func(), bool)
	}); ok {
		owner := ""
		if cacheUserID != nil {
			owner = *cacheUserID
		}
		release, allowed := gate.TryBeginMetadataEdit(libraryID, owner)
		if !allowed {
			writeCodedError(w, http.StatusConflict, domain.ErrLibScanBusy)
			return nil
		}
		return release
	}
	return beginLibraryEdit(w, h.LibraryEdits, libraryID)
}

func (h *MetadataHandler) Save(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	var req struct {
		TrackID      string `json:"track_id"`
		FileHash     string `json:"file_hash"`
		TrackExtID   string `json:"track_external_id"`
		Source       string `json:"source"`
		Title        string `json:"title"`
		Album        string `json:"album"`
		Year         int    `json:"year"`
		Genre        string `json:"genre"`
		AlbumExtID   string `json:"album_external_id"`
		VersionLabel string `json:"version_label"`
		Artists      []struct {
			Name       string `json:"name"`
			ExternalID string `json:"external_id"`
			Source     string `json:"source"`
		} `json:"artists"`
		Albums []struct {
			ID         string `json:"id"`
			Title      string `json:"title"`
			ExternalID string `json:"external_id"`
			Artist     string `json:"artist"`
			Source     string `json:"source"`
		} `json:"albums"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileHash == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaFileHashRequired)
		return
	}
	artistsProvided := req.Artists != nil
	// Omitted lists allow partial edits; explicit replacements must be non-empty.
	if (artistsProvided && len(req.Artists) == 0) || (req.Albums != nil && len(req.Albums) == 0) {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaInvalidRequest)
		return
	}
	req.TrackExtID = strings.TrimSpace(req.TrackExtID)

	// Reject unknown metadata sources up front so no code path (track update
	// or user-metadata cache) accepts a value that breaks equality checks
	// and version grouping.
	// Track edits publish a shared correction in the library owner's scope.
	// Hash-only edits retain the caller's own scope.
	cacheUserID := userID
	release := h.beginTrackEdit(w, r, req.TrackID, &cacheUserID)
	if release == nil {
		return
	}
	defer release()
	reg := h.newRegistry(r.Context())
	if req.Source != "" && !isValidSource(utils.NormalizeSource(req.Source), reg) {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaUnsupportedSource)
		return
	}
	for i := range req.Artists {
		if req.Artists[i].Source != "" {
			src := utils.NormalizeSource(req.Artists[i].Source)
			// Artist IDs keep their namespace even when that provider is
			// disabled for lookups. Existing associations must remain savable.
			if src != "musicbrainz" && src != "netease" && !isValidSource(src, reg) {
				writeCodedError(w, http.StatusBadRequest, domain.ErrMetaUnsupportedSource)
				return
			}
			req.Artists[i].Source = src
		}
	}
	for i := range req.Albums {
		if req.Albums[i].Source != "" {
			src := utils.NormalizeSource(req.Albums[i].Source)
			if !isValidSource(src, reg) {
				writeCodedError(w, http.StatusBadRequest, domain.ErrMetaUnsupportedSource)
				return
			}
			req.Albums[i].Source = src
		}
	}

	// The effective source for this save: an explicit request source wins,
	// else the track's current source, else the default source.
	effSource := utils.NormalizeSource(req.Source)
	if effSource == "" {
		effSource = utils.DefaultSource
	}
	if req.Source == "" && req.TrackID != "" {
		if track, err := h.trackRepo.FindByID(r.Context(), req.TrackID); err == nil && track.MetadataSource != "" {
			effSource = track.MetadataSource
		}
	}

	// If TrackExtID is provided but album data incomplete, look up from MB
	if req.TrackExtID != "" {
		needsEnrich := req.Album == "" || req.AlbumExtID == ""
		if !needsEnrich && len(req.Artists) > 0 {
			allKnown := true
			for _, a := range req.Artists {
				if a.Name == "" || a.Name == "Unknown Artist" {
					allKnown = false
					break
				}
			}
			if !allKnown {
				needsEnrich = true
			}
		}
		if needsEnrich {
			// Resolve the track through its source: a NetEase external id
			// must not be sent to the MusicBrainz resolver.
			result, err := h.lookupEnrichment(r.Context(), effSource, req.TrackExtID)
			if err != nil {
				logger.Error("[metadata] enrich failed for %s: %v", req.TrackExtID, err)
			} else if result != nil {
				if req.Album == "" && result.Album != "" {
					req.Album = result.Album
				}
				if req.AlbumExtID == "" && result.AlbumExternalID != "" {
					req.AlbumExtID = result.AlbumExternalID
				}
				if req.Year == 0 && result.Year != 0 {
					req.Year = result.Year
				}
				if req.Genre == "" && result.Genre != "" {
					req.Genre = result.Genre
				}
				if (req.TrackID == "" && !artistsProvided) || (len(req.Artists) == 1 && req.Artists[0].Name == "Unknown Artist") {
					var filled []struct {
						Name       string `json:"name"`
						ExternalID string `json:"external_id"`
						Source     string `json:"source"`
					}
					for _, ar := range result.Artists {
						filled = append(filled, struct {
							Name       string `json:"name"`
							ExternalID string `json:"external_id"`
							Source     string `json:"source"`
						}{Name: ar.Name, ExternalID: ar.ExternalID, Source: effSource})
					}
					if len(filled) > 0 {
						req.Artists = filled
					}
				}
			}
		}
	}

	// Encode the artist list with a separator that cannot occur in a name so
	// comma-bearing names (e.g. "Last, First") survive the user-cache
	// round-trip (utils.SplitArtistNames decodes it).
	artistNames := make([]string, 0, len(req.Artists))
	for _, a := range req.Artists {
		artistNames = append(artistNames, a.Name)
	}
	artistStr := utils.JoinArtistNames(artistNames)

	// The cache records the source this save is based on (effSource: the
	// request's effective new source, else the track's current source) so the
	// user source re-provides a consistent (source, external id) pair. When
	// no new id is provided but the track already carries one, that id is
	// cached too — caching (source, "") would hand the registry a degenerate
	// pair that could re-identify the track back to an empty id.
	cacheSource := effSource
	cacheExtID := req.TrackExtID
	if cacheExtID == "" && req.TrackID != "" {
		if t, err := h.trackRepo.FindByID(r.Context(), req.TrackID); err == nil {
			// Only reuse the track's current id when it lives in the same
			// namespace as the effective source: caching (newSource, oldId)
			// would feed the registry a pair the track itself no longer
			// carries (its id is cleared on a real source switch below).
			if sourceMatches(t.MetadataSource, effSource) {
				cacheExtID = t.ExternalID
			}
		}
	}

	// A non-empty title in Save confirms that title, even if the text is unchanged.
	correction := &repository.UserMetadata{
		UserID:         cacheUserID,
		FileHash:       req.FileHash,
		MetadataSource: cacheSource,
		ExternalID:     cacheExtID,
		Title:          req.Title,
		Artist:         artistStr,
		PreserveArtist: !artistsProvided,
		Album:          req.Album,
		Year:           req.Year,
		Genre:          req.Genre,
	}
	if req.TrackID == "" {
		if err := h.umRepo.Upsert(r.Context(), correction); err != nil {
			writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
			return
		}
	}

	// Immediately update all metadata in DB
	if req.TrackID != "" {
		track, err := h.trackRepo.FindByID(r.Context(), req.TrackID)
		if err != nil {
			writeCodedError(w, http.StatusNotFound, domain.ErrMetaTrackNotFound)
			return
		}
		if track.Hash != "" && track.Hash != correction.FileHash {
			writeCodedError(w, http.StatusConflict, domain.ErrMetaInvalidRequest)
			return
		}
		// A source switch must come with an ID in the new source's namespace.
		if req.TrackExtID == "" && req.Source != "" && !sourceMatches(track.MetadataSource, effSource) {
			writeCodedError(w, http.StatusBadRequest, domain.ErrMetaInvalidRequest)
			return
		}
		albumDetails := make(map[[2]string]*port.AlbumDetail)
		artistCountries := make(map[[2]string]string)
		lookupArtistCountry := func(source, id string) {
			if source == "" || id == "" {
				return
			}
			key := [2]string{source, id}
			if _, checked := artistCountries[key]; checked {
				return
			}
			artistCountries[key] = ""
			if artist, err := h.artistRepo.FindBySourceAndID(r.Context(), source, id); err == nil && artist.Country != "" {
				return
			}
			for _, provider := range reg.Sources() {
				if provider.Name() != source {
					continue
				}
				detail, err := provider.LookupArtist(r.Context(), id)
				if err != nil {
					logger.Info("[metadata] save artist details %s/%s: %v", source, id, err)
				} else if detail != nil {
					artistCountries[key] = detail.Country
				}
				break
			}
		}
		for _, artist := range req.Artists {
			lookupArtistCountry(artist.Source, artist.ExternalID)
		}
		for _, entry := range req.Albums {
			if entry.ID != "" || entry.ExternalID == "" || entry.Source == "" {
				continue
			}
			key := [2]string{entry.Source, entry.ExternalID}
			if _, checked := albumDetails[key]; checked {
				continue
			}
			albumDetails[key] = nil
			for _, source := range reg.Sources() {
				if source.Name() != entry.Source {
					continue
				}
				detail, err := source.LookupAlbum(r.Context(), entry.ExternalID)
				if err != nil {
					logger.Info("[metadata] save album details %s/%s: %v", entry.Source, entry.ExternalID, err)
				} else {
					albumDetails[key] = detail
					if detail != nil {
						lookupArtistCountry(entry.Source, detail.ArtistID)
					}
				}
				break
			}
		}
		oldExtID, oldSource := track.ExternalID, track.MetadataSource
		previous := *track
		tx, err := h.db.BeginTx(r.Context(), nil)
		if err != nil {
			writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateTrack)
			return
		}
		defer tx.Rollback()
		entities := h.entities.WithTx(tx)
		artists := h.artistRepo.WithTx(tx)
		albums := h.albumRepo.WithTx(tx)
		resolveArtist := func(source, id, name string) (*domain.Artist, error) {
			country := artistCountries[[2]string{source, id}]
			artist, err := entities.FindOrCreateArtist(r.Context(), source, id, name, country)
			if err != nil {
				return nil, err
			}
			if artist.Country == "" && country != "" {
				if err := artists.FillMissingCountry(r.Context(), artist.ID, country); err != nil {
					return nil, err
				}
			}
			return artist, nil
		}
		var trackAlbums []*domain.TrackAlbum
		{
			if req.TrackExtID != "" {
				// If the title changed, the track was re-identified as a
				// different song. Clear all old aliases so stale entries in
				// external_ids cannot match this track via @> queries.
				if req.Title != "" && track.Title != "" && track.Title != req.Title {
					track.ExternalIDs = map[string]string{}
				}
				// Adopt the effective source BEFORE SetExternalID so the id
				// lands under the correct namespace (SetExternalID keys the
				// alias table on MetadataSource). A new external id for a
				// legacy/empty track adopts effSource.
				if track.MetadataSource != effSource {
					track.MetadataSource = effSource
				}
				track.SetExternalID(req.TrackExtID)
			}
			if req.Title != "" {
				track.Title = metadata.TrimParenSuffix(req.Title)
				track.TitleSource = domain.TitleSourceUser
			}
			if req.VersionLabel != "" {
				track.VersionLabel = req.VersionLabel
			}
			if req.Title != "" {
				correction.Title = track.Title
			}
			// Update artists association
			var newArtists []*domain.TrackArtist
			artistIDs := make(map[string]bool)
			for _, ar := range req.Artists {
				a, err := resolveArtist(ar.Source, ar.ExternalID, ar.Name)
				if err != nil {
					logger.Error("[metadata] save resolve artist: %v", err)
					writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateArtists)
					return
				}
				if artistIDs[a.ID] {
					continue
				}
				artistIDs[a.ID] = true
				newArtists = append(newArtists, &domain.TrackArtist{
					ArtistID:  a.ID,
					Role:      "performer",
					SortOrder: len(newArtists),
					Artist:    a,
				})
			}
			if len(newArtists) > 0 {
				track.Artists = newArtists
			}

			// Resolve artist helper for new albums
			resolveArtistID := func(artistName, artistExtID, source string) (string, error) {
				if artistName == "" && artistExtID == "" && len(track.Artists) > 0 {
					return track.Artists[0].ArtistID, nil
				}
				a, err := resolveArtist(source, artistExtID, artistName)
				if err != nil {
					return "", err
				}
				return a.ID, nil
			}
			// Resolve or create album from request entry.
			type albumUpdate struct {
				source, externalID, genre, country string
				year                               int
			}
			pendingAlbumUpdates := make(map[string]albumUpdate)
			// When source is empty the album has no platform source — skip
			// LookupAlbum and save directly with the default source.
			resolveAlbum := func(al struct {
				ID         string `json:"id"`
				Title      string `json:"title"`
				ExternalID string `json:"external_id"`
				Artist     string `json:"artist"`
				Source     string `json:"source"`
			}) (string, error) {
				if al.ID != "" {
					return al.ID, nil
				}
				source := al.Source
				if source == "" {
					source = utils.DefaultSource
				}
				artistID := ""
				var year int
				var country, genre string
				if detail := albumDetails[[2]string{al.Source, al.ExternalID}]; detail != nil {
					year, genre, country = detail.Year, detail.Genre, detail.Country
					if detail.ArtistName != "" {
						var err error
						artistID, err = resolveArtistID(detail.ArtistName, detail.ArtistID, source)
						if err != nil {
							return "", err
						}
					}
				}
				if artistID == "" {
					var err error
					artistID, err = resolveArtistID(al.Artist, "", al.Source)
					if err != nil {
						return "", err
					}
				}
				if al.ExternalID != "" || al.Title != "" {
					album, err := entities.PrepareAlbumForSave(r.Context(), source, al.ExternalID, al.Title, artistID, year, genre, country)
					if err != nil {
						return "", err
					}
					if album != nil {
						pendingAlbumUpdates[album.ID] = albumUpdate{source: source, externalID: al.ExternalID, year: year, genre: genre, country: country}
						return album.ID, nil
					}
				}
				return "", errors.New("album has no title or external ID")
			}

			// Replace track_albums only when an album list was provided.
			if req.Albums != nil {
				albumIDs := make(map[string]bool)
				for _, al := range req.Albums {
					albumID, err := resolveAlbum(al)
					if err != nil {
						logger.Error("[metadata] save resolve album: %v", err)
						writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaSaveAlbums)
						return
					}
					if albumIDs[albumID] {
						continue
					}
					albumIDs[albumID] = true
					link := &domain.TrackAlbum{AlbumID: albumID, DiscNumber: 1}
					for _, existing := range track.Albums {
						if existing.AlbumID == albumID {
							link.TrackNumber, link.DiscNumber = existing.TrackNumber, existing.DiscNumber
							break
						}
					}
					trackAlbums = append(trackAlbums, link)
				}
			}
			var albumIDs []string
			for _, links := range [][]*domain.TrackAlbum{previous.Albums, trackAlbums} {
				for _, link := range links {
					albumIDs = append(albumIDs, link.AlbumID)
				}
			}
			if previous.CoverImageID != nil && (oldExtID != track.ExternalID || !sourceMatches(oldSource, track.MetadataSource)) {
				coverAlbums, err := repository.BorrowedCoverAlbumIDs(r.Context(), tx, track.ID)
				if err != nil {
					writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaSaveAlbums)
					return
				}
				albumIDs = append(albumIDs, coverAlbums...)
			}
			if err := repository.LockAlbumsForUpdate(r.Context(), tx, albumIDs); err != nil {
				logger.Error("[metadata] lock save albums: %v", err)
				writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaSaveAlbums)
				return
			}
			for id, update := range pendingAlbumUpdates {
				album, err := albums.FindByID(r.Context(), id)
				if err == nil {
					err = entities.AttachAlbumIDForSave(r.Context(), album, update.source, update.externalID)
				}
				if err == nil {
					year, genre, country := album.Year, album.Genre, album.Country
					if album.Year == 0 {
						album.Year = update.year
					}
					if album.Genre == "" {
						album.Genre = update.genre
					}
					if album.Country == "" {
						album.Country = update.country
					}
					if album.Year != year || album.Genre != genre || album.Country != country {
						err = albums.Update(r.Context(), album)
					}
				}
				if err != nil {
					logger.Error("[metadata] save album details: %v", err)
					writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaSaveAlbums)
					return
				}
			}
			if req.Albums != nil {
				// Apply user-edited year/genre to first album
				if len(trackAlbums) > 0 && (req.Year != 0 || req.Genre != "") {
					if album, err := albums.FindByID(r.Context(), trackAlbums[0].AlbumID); err == nil {
						updated := false
						if req.Year != 0 && album.Year == 0 {
							album.Year = req.Year
							updated = true
						}
						if req.Genre != "" {
							album.Genre = req.Genre
							updated = true
						}
						if updated {
							if err := albums.Update(r.Context(), album); err != nil {
								logger.Error("[metadata] save year/genre: Update error: %v", err)
								writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateAlbumYearGenre)
								return
							}
						}
					} else {
						logger.Error("[metadata] save year/genre: FindByID error: %v", err)
						writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateAlbumYearGenre)
						return
					}
				}
			} else {
				// Backward compat: update first album metadata
				var albumID string
				if len(track.Albums) > 0 {
					albumID = track.Albums[0].AlbumID
				}
				if albumID != "" && (req.Album != "" || req.AlbumExtID != "" || req.Year != 0 || req.Genre != "") {
					if album, err := albums.FindByID(r.Context(), albumID); err == nil {
						if req.Album != "" {
							album.Title = req.Album
						}
						if req.AlbumExtID != "" {
							album.ExternalID = req.AlbumExtID
							// Keep the (source, external_id) pair consistent
							// with the effective save source so FindBySourceAndID
							// and version grouping stay aligned.
							if album.MetadataSource != effSource {
								album.MetadataSource = effSource
							}
						}
						if req.Year != 0 {
							album.Year = req.Year
						}
						if req.Genre != "" {
							album.Genre = req.Genre
						}
						if err := albums.Update(r.Context(), album); err != nil {
							writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaSaveAlbums)
							return
						}
					} else {
						writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaSaveAlbums)
						return
					}
				}
			}
			if err := h.trackRepo.SaveUserCorrection(r.Context(), tx, track, &previous, correction, req.Title != "", newArtists, trackAlbums); err != nil {
				logger.Error("[metadata] save track update error: %v", err)
				writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateTrack)
				return
			}
			if err := tx.Commit(); err != nil {
				logger.Error("[metadata] commit track edit: %v", err)
				writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateTrack)
				return
			}
		}

		identityChanged := oldExtID != track.ExternalID || !sourceMatches(oldSource, track.MetadataSource)
		if identityChanged {
			if err := h.reResolveVersions(r.Context(), track.LibraryID, oldExtID, track.ExternalID, track.ID, oldSource); err != nil {
				logger.Info("[metadata] reResolveVersions: %v", err)
			}
			if err := h.trackRepo.RefreshAlbumsAfterRegroup(r.Context(), track, &previous); err != nil {
				logger.Error("[metadata] refresh album stats after regroup: %v", err)
			}
		}
		if h.covers != nil {
			for _, link := range trackAlbums {
				album, err := h.albumRepo.FindByID(r.Context(), link.AlbumID)
				if err == nil && album.CoverImageID == nil && album.Title != domain.UnknownAlbumName {
					if err := h.covers.BackfillAlbumCover(r.Context(), album, false); err != nil {
						logger.Info("[metadata] save backfill album cover for %s: %v", album.ID, err)
					}
				}
			}
		}
		// Cover management: only when metadata actually changed
		if h.covers != nil && (identityChanged || req.Title != "") {
			if saved, err := h.trackRepo.FindByID(r.Context(), req.TrackID); err == nil {
				if saved.CoverImageID == nil {
					var album *domain.Album
					if len(saved.Albums) > 0 {
						if a, err := h.albumRepo.FindByID(r.Context(), saved.Albums[0].AlbumID); err == nil {
							album = a
						}
					}
					q := port.MetadataQuery{Title: saved.Title}
					if album != nil && album.Title != "" {
						q.Album = album.Title
					}
					if len(saved.Artists) > 0 && saved.Artists[0].Artist != nil {
						q.Artist = saved.Artists[0].Artist.Name
					}
					candidates, cerr := h.newRegistry(r.Context()).SearchCandidates(r.Context(), q)
					if cerr != nil {
						logger.Info("[metadata] save cover search candidates for %s: %v", saved.ID, cerr)
					}
					for _, c := range candidates {
						if c.CoverArtURL != "" && c.Score >= 0.5 {
							if err := h.covers.ImportTrackCoverURL(r.Context(), saved.LibraryID, saved, album, c.CoverArtURL); err != nil {
								logger.Error("[metadata] save import cover error for %s: %v", saved.ID, err)
							}
							break
						}
					}
					if album != nil && album.CoverImageID == nil {
						if err := h.covers.BackfillAlbumCover(r.Context(), album, false); err != nil {
							logger.Error("[metadata] save backfill album cover error for %s: %v", album.ID, err)
						}
					}
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

func (h *MetadataHandler) SearchTrack(w http.ResponseWriter, r *http.Request) {
	// AuthMiddleware on the /api subrouter ensures the request is authenticated.
	_ = middleware.GetUserID(r.Context())
	var req struct {
		TrackID    string  `json:"track_id"`
		ExternalID *string `json:"external_id"`
		Source     string  `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaInvalidRequest)
		return
	}

	var externalID string
	if req.ExternalID != nil {
		externalID = strings.TrimSpace(*req.ExternalID)
		if externalID == "" {
			writeCodedError(w, http.StatusBadRequest, domain.ErrMetaInvalidRequest)
			return
		}
	}
	source := utils.NormalizeSource(req.Source)
	if externalID != "" && source == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaSourceRequired)
		return
	}
	var fileHash string

	// Use the saved metadata only when opening the editor, not when the
	// user explicitly asks a source to resolve an ID.
	if req.TrackID != "" {
		if track, err := h.trackRepo.FindByID(r.Context(), req.TrackID); err == nil {
			fileHash = track.Hash

			if externalID == "" {
				// Check DB completeness using TrackHasBasicMeta (title, one
				// non-Unknown artist, one non-Unknown album). External_id and
				// album_external_id are deliberately excluded: if the DB has
				// song/artist/album names but no external IDs, querying a source
				// for those names would produce the same result as the existing
				// search path, so we skip the round-trip and let the user edit
				// manually or search via the external ID field.
				if ok, err := h.trackRepo.TrackHasBasicMeta(r.Context(), track.ID); err != nil {
					logger.Error("[metadata] SearchTrack TrackHasBasicMeta error for %s: %v", track.ID, err)
				} else if ok {
					// DB has all required fields → return directly
					tals, _ := h.trackRepo.LoadTrackAlbums(r.Context(), track.ID)
					resp := map[string]interface{}{
						"matched":           true,
						"cached":            true,
						"file_hash":         fileHash,
						"title":             track.Title,
						"track_external_id": track.ExternalID,
						"source":            track.MetadataSource,
						"artists":           h.buildTrackArtists(r.Context(), track.ID),
						"albums":            h.buildTrackAlbums(r.Context(), track),
					}
					if len(tals) > 0 && tals[0].Album != nil {
						resp["year"] = tals[0].Album.Year
						resp["genre"] = tals[0].Album.Genre
						resp["album_external_id"] = tals[0].Album.ExternalID
					}
					writeJSON(w, http.StatusOK, resp)
					return
				}

				// DB not complete → use track's own external_id if available
				if track.ExternalID != "" && track.MetadataSource != "" {
					source := sourceOrDefaultSource(track.MetadataSource)
					result, err := h.lookupEnrichment(r.Context(), source, track.ExternalID)
					if err != nil {
						logger.Error("[metadata] SearchTrack lookupEnrichment error: %v", err)
						writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaLookupEnrichment)
						return
					}
					if result != nil {
						var artists []map[string]interface{}
						for _, ar := range result.Artists {
							artists = append(artists, map[string]interface{}{
								"name":        ar.Name,
								"external_id": ar.ExternalID,
								"role":        "performer",
								"source":      source,
							})
						}
						writeJSON(w, http.StatusOK, map[string]interface{}{
							"matched":           true,
							"file_hash":         fileHash,
							"title":             result.Title,
							"album":             result.Album,
							"year":              result.Year,
							"genre":             result.Genre,
							"track_external_id": result.TrackExternalID,
							"album_external_id": result.AlbumExternalID,
							"source":            source,
							"artists":           artists,
							"albums":            h.buildTrackAlbums(r.Context(), track),
						})
						return
					}
				}

				// No external_id on track → return current DB data as-is
				// so the user can see what's there and edit manually or
				// search via the external ID field.
				resp := map[string]interface{}{
					"matched":           true,
					"cached":            true,
					"file_hash":         fileHash,
					"title":             track.Title,
					"track_external_id": track.ExternalID,
					"source":            track.MetadataSource,
					"artists":           h.buildTrackArtists(r.Context(), track.ID),
					"albums":            h.buildTrackAlbums(r.Context(), track),
				}
				tals, _ := h.trackRepo.LoadTrackAlbums(r.Context(), track.ID)
				if len(tals) > 0 && tals[0].Album != nil {
					resp["year"] = tals[0].Album.Year
					resp["genre"] = tals[0].Album.Genre
					resp["album_external_id"] = tals[0].Album.ExternalID
				}
				writeJSON(w, http.StatusOK, resp)
				return
			}
		}
	}

	if externalID != "" {
		result, err := h.lookupEnrichment(r.Context(), source, externalID)
		if err != nil {
			logger.Error("[metadata] SearchTrack lookupEnrichment error: %v", err)
			writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaLookupEnrichment)
			return
		}
		if result != nil {
			var artists []map[string]interface{}
			for _, ar := range result.Artists {
				artists = append(artists, map[string]interface{}{
					"name":        ar.Name,
					"external_id": ar.ExternalID,
					"role":        "performer",
					"source":      source,
				})
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"matched":           true,
				"file_hash":         fileHash,
				"title":             result.Title,
				"album":             result.Album,
				"year":              result.Year,
				"genre":             result.Genre,
				"track_external_id": result.TrackExternalID,
				"album_external_id": result.AlbumExternalID,
				"source":            source,
				"artists":           artists,
			})
		} else {
			writeJSON(w, http.StatusOK, map[string]interface{}{"matched": false, "file_hash": fileHash})
		}
		return
	}

	writeCodedError(w, http.StatusBadRequest, domain.ErrMetaInvalidRequest)
}
func (h *MetadataHandler) Identify(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		writeCodedError(w, http.StatusUnauthorized, domain.ErrUnauthorized)
		return
	}

	var req struct {
		TrackID    string `json:"track_id"`
		ExternalID string `json:"external_id"`
		Source     string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TrackID == "" || req.ExternalID == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaInvalidRequest)
		return
	}
	release := h.beginTrackEdit(w, r, req.TrackID, nil)
	if release == nil {
		return
	}
	defer release()
	track, err := h.trackRepo.FindByID(r.Context(), req.TrackID)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrMetaTrackNotFound)
		return
	}

	// An explicit request source wins; otherwise the id is resolved against
	// the track's current source.
	source := utils.NormalizeSource(req.Source)
	if source == "" {
		source = sourceOrDefaultSource(track.MetadataSource)
	}
	result, err := h.lookupEnrichment(r.Context(), source, req.ExternalID)
	if err != nil {
		logger.Error("[metadata] Identify lookupEnrichment error: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaLookupEnrichment)
		return
	}
	if result == nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrMetaNotFoundInSource)
		return
	}

	// A source switch drops the stale alias under the old source first, then
	// the new primary id is adopted under the resolved source.
	if track.MetadataSource != source && track.ExternalID != "" {
		track.SetExternalID("")
	}
	if track.MetadataSource != source {
		track.MetadataSource = source
	}
	if result.TrackExternalID != "" {
		track.SetExternalID(result.TrackExternalID)
	}
	if result.Title != "" {
		track.Title = metadata.TrimParenSuffix(result.Title)
		track.TitleSource = result.TitleSource()
	}
	updateTrack := h.trackRepo.UpdateWithoutTitle
	if result.Title != "" {
		updateTrack = h.trackRepo.Update
	}
	// Identification updates metadata on the linked entities below; it does
	// not replace the album links or their user-selected order.
	trackFields := *track
	trackFields.Albums = nil
	if err := updateTrack(r.Context(), &trackFields); err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateTrack)
		return
	}

	if result.ArtistExternalID != "" {
		if tas, err := h.trackRepo.LoadTrackArtists(r.Context(), track.ID); err == nil && len(tas) > 0 {
			// Migrate every associated artist whose (source, external_id)
			// pair does not match the just-resolved source: a stale id from
			// another namespace must not survive a source switch. Only the
			// primary artist (i==0) adopts the enriched id; secondary artists
			// have no enriched id, so their stale id is cleared instead.
			for i, ta := range tas {
				artist, err := h.artistRepo.FindByID(r.Context(), ta.ArtistID)
				if err != nil {
					continue
				}
				if artist.ExternalID != "" && sourceMatches(artist.MetadataSource, source) {
					continue // already consistent
				}
				if i == 0 {
					artist.ExternalID = result.ArtistExternalID
				} else if artist.ExternalID != "" {
					artist.ExternalID = ""
				}
				artist.MetadataSource = source
				h.artistRepo.Update(r.Context(), artist)
			}
		}
	}

	if result.AlbumExternalID != "" {
		var albumID string
		if len(track.Albums) > 0 {
			albumID = track.Albums[0].AlbumID
		}
		if albumID != "" {
			if album, err := h.albumRepo.FindByID(r.Context(), albumID); err == nil &&
				(album.ExternalID == "" || !sourceMatches(album.MetadataSource, source)) {
				album.ExternalID = result.AlbumExternalID
				album.MetadataSource = source
				if result.Year != 0 {
					album.Year = result.Year
				}
				if result.Genre != "" {
					album.Genre = result.Genre
				}
				h.albumRepo.Update(r.Context(), album)
			}
		}
	}

	resp := map[string]interface{}{
		"track_id":    track.ID,
		"external_id": result.TrackExternalID,
		"title":       result.Title,
		"source":      source,
	}
	if result.Artist != "" {
		resp["artist"] = result.Artist
	}
	if result.Album != "" {
		resp["album"] = result.Album
	}
	if result.Genre != "" {
		resp["genre"] = result.Genre
	}
	if result.Year != 0 {
		resp["year"] = result.Year
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *MetadataHandler) Reidentify(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		writeCodedError(w, http.StatusUnauthorized, domain.ErrUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	r = r.WithContext(ctx)

	var req struct {
		TrackID  string `json:"track_id"`
		FileHash string `json:"file_hash"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TrackID == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaInvalidRequest)
		return
	}

	cacheUserID := userID
	release := h.beginTrackEdit(w, r, req.TrackID, &cacheUserID)
	if release == nil {
		return
	}
	defer release()

	track, err := h.trackRepo.FindByID(r.Context(), req.TrackID)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrMetaTrackNotFound)
		return
	}

	// Probe the file to get fresh metadata (same as scanner flow)
	probeCtx, cancelProbe := context.WithTimeout(r.Context(), 15*time.Second)
	meta, err := metadata.ProbeContext(probeCtx, track.FilePath)
	cancelProbe()
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaProbeFile)
		return
	}
	registry := h.newRegistry(r.Context())
	q := metadata.QueryFromAudioMeta(meta)
	q.TitleFromFilename = true // Relax identification without changing the title's provenance.
	if meta.HasLyrics {
		q.FileFields |= port.FileFieldLyrics
	}
	if meta.HasCoverArt {
		q.FileFields |= port.FileFieldCover
	}
	candidate, err := registry.Identify(r.Context(), q)
	if err != nil {
		logger.Error("[metadata] Reidentify Identify error: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaIdentifyTrack)
		return
	}
	enrichment := metadata.CandidateToEnrichment(candidate)
	previous := *track
	var replaceArtists []*domain.TrackArtist
	var replaceAlbums []*domain.TrackAlbum

	if enrichment != nil {
		oldExtID := track.ExternalID
		oldSource := track.MetadataSource
		changed := oldExtID != enrichment.TrackExternalID || !sourceMatches(oldSource, enrichment.Source)

		if changed {
			// Prepare replacements before committing the track and links together.
			track.Albums = nil
			track.Artists = nil
			track.ExternalID = ""
			track.ExternalIDs = map[string]string{}
			track.MetadataSource = ""
			track.Version = 0

			// Re-apply artists from enrichment
			newArtists := []*domain.TrackArtist{}
			for _, ar := range enrichment.Artists {
				if ar.Name == "" {
					continue
				}
				a := h.findOrCreateArtist(r.Context(), ar.Name, ar.ExternalID, enrichment.Source)
				if a == nil {
					writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateArtists)
					return
				}
				newArtists = append(newArtists, &domain.TrackArtist{
					ArtistID:  a.ID,
					Role:      "performer",
					SortOrder: len(newArtists),
					Artist:    a,
				})
			}
			if len(newArtists) == 0 {
				unknown := h.findOrCreateArtist(r.Context(), "Unknown Artist", "", "")
				if unknown == nil {
					writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateArtists)
					return
				}
				newArtists = append(newArtists, &domain.TrackArtist{ArtistID: unknown.ID, Role: "performer", Artist: unknown})
			}
			replaceArtists = newArtists
			track.Artists = newArtists

			// Re-apply album from enrichment
			replaceAlbums = []*domain.TrackAlbum{}
			var restoredAlbumTitle string
			if enrichment.AlbumExternalID != "" || enrichment.Album != "" {
				album, err := h.resolveReidentifiedAlbum(r.Context(), enrichment, newArtists)
				if err != nil {
					logger.Error("[metadata] reidentify resolve album: %v", err)
					writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateAlbum)
					return
				}
				restoredAlbumTitle = album.Title
				replaceAlbums = append(replaceAlbums, &domain.TrackAlbum{AlbumID: album.ID, Album: album, TrackNumber: meta.TrackNumber, DiscNumber: meta.DiscNumber})
			}

			// Update track metadata
			track.MetadataSource = enrichment.Source
			if enrichment.TrackExternalID != "" {
				track.SetExternalID(enrichment.TrackExternalID)
			}
			track.Title, track.TitleSource = scanner.SelectTrackTitle(meta, enrichment, newArtists, restoredAlbumTitle)
			if err := h.trackRepo.CommitReidentification(r.Context(), track, &previous, replaceArtists, replaceAlbums, cacheUserID); err != nil {
				logger.Error("[metadata] reidentify (changed) update error: %v", err)
				writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateTrack)
				return
			}

			// Re-resolve version groups
			if err := h.reResolveVersions(r.Context(), track.LibraryID, oldExtID, track.ExternalID, track.ID, oldSource); err != nil {
				logger.Error("[metadata] reidentify reResolveVersions error: %v", err)
			}

			// Delete old covers before fetching new ones
			if h.covers != nil {
				if err := h.covers.ClearAutomaticTrackCover(r.Context(), track); err != nil {
					logger.Info("[metadata] reidentify delete old covers for %s: %v", track.ID, err)
				}
			}

			if h.covers != nil {
				var album *domain.Album
				if tals, err := h.trackRepo.LoadTrackAlbums(r.Context(), track.ID); err == nil && len(tals) > 0 {
					if a, err := h.albumRepo.FindByID(r.Context(), tals[0].AlbumID); err == nil {
						album = a
					}
				}
				if track.CoverImageID == nil {
					q := port.MetadataQuery{Title: track.Title}
					if album != nil && album.Title != "" {
						q.Album = album.Title
					}
					if len(track.Artists) > 0 && track.Artists[0].Artist != nil {
						q.Artist = track.Artists[0].Artist.Name
					}
					candidates, cerr := h.newRegistry(r.Context()).SearchCandidates(r.Context(), q)
					if cerr != nil {
						logger.Info("[metadata] reidentify cover search candidates for %s: %v", track.ID, cerr)
					}
					for _, c := range candidates {
						if c.CoverArtURL != "" && c.Score >= 0.5 {
							if err := h.covers.ImportTrackCoverURL(r.Context(), track.LibraryID, track, album, c.CoverArtURL); err != nil {
								logger.Error("[metadata] reidentify cover import error for %s: %v", track.ID, err)
							}
							break
						}
					}
				}
				if album != nil && album.CoverImageID == nil {
					if err := h.covers.BackfillAlbumCover(r.Context(), album, false); err != nil {
						logger.Info("[metadata] reidentify backfill album cover for %s: %v", album.ID, err)
					}
				}
			}
		} else {
			// Same external id and source — apply enrichment incrementally.
			var savedArtists []*domain.TrackArtist
			if len(enrichment.Artists) > 0 && !hasKnownPerformer(track.Artists) {
				for _, ar := range enrichment.Artists {
					if ar.Name == "" {
						continue
					}
					a := h.findOrCreateArtist(r.Context(), ar.Name, ar.ExternalID, enrichment.Source)
					if a == nil {
						writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateArtists)
						return
					}
					savedArtists = append(savedArtists, &domain.TrackArtist{ArtistID: a.ID, Artist: a, Role: "performer", SortOrder: len(savedArtists)})
				}
				if len(savedArtists) > 0 {
					for _, link := range track.Artists {
						if link.Role != "performer" {
							other := *link
							other.SortOrder = len(savedArtists)
							savedArtists = append(savedArtists, &other)
						}
					}
					replaceArtists = savedArtists
				}
			}
			if track.MetadataSource != enrichment.Source && track.ExternalID != "" {
				track.SetExternalID("")
			}
			track.MetadataSource = enrichment.Source
			if enrichment.TrackExternalID != "" {
				track.SetExternalID(enrichment.TrackExternalID)
			}
			if savedArtists == nil {
				savedArtists = track.Artists
			}
			if enrichment.AlbumExternalID != "" {
				album, err := h.resolveReidentifiedAlbum(r.Context(), enrichment, savedArtists)
				if err != nil {
					logger.Error("[metadata] reidentify resolve album: %v", err)
					writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateAlbum)
					return
				}
				replaceAlbums = []*domain.TrackAlbum{{AlbumID: album.ID, Album: album, TrackNumber: meta.TrackNumber, DiscNumber: meta.DiscNumber}}
				for _, link := range track.Albums {
					if link.AlbumID == album.ID {
						replaceAlbums[0].TrackNumber, replaceAlbums[0].DiscNumber = link.TrackNumber, link.DiscNumber
						break
					}
				}
				track.Albums = replaceAlbums
			}
			var albumTitles []string
			for _, link := range track.Albums {
				if link.Album != nil {
					albumTitles = append(albumTitles, link.Album.Title)
				}
			}
			track.Title, track.TitleSource = scanner.SelectTrackTitle(meta, enrichment, savedArtists, albumTitles...)
			if err := h.trackRepo.CommitReidentification(r.Context(), track, &previous, replaceArtists, replaceAlbums, cacheUserID); err != nil {
				logger.Error("[metadata] reidentify (incremental) update error: %v", err)
				writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateTrack)
				return
			}

			// Restore cover
			if track.CoverImageID == nil && h.covers != nil {
				var album *domain.Album
				if len(track.Albums) > 0 {
					album, err = h.albumRepo.FindByID(r.Context(), track.Albums[0].AlbumID)
					if err != nil {
						logger.Error("[metadata] reidentify album load error for %s: %v", track.ID, err)
						album = nil
					}
				}
				if err := h.covers.EnsureTrackCover(r.Context(), track.LibraryID, track, album, true, true); err != nil {
					logger.Error("[metadata] reidentify cover ensure error for %s: %v", track.ID, err)
				}
			}
		}
	} else {
		// No MB match — apply probe data directly (fresh first-scan state).
		// The source is reset too: a stale source with an empty id would form
		// a degenerate (source, "") pair that pollutes source-inferred lookups,
		// and every alias is dropped so no stale id can match later.
		track.ExternalID = ""
		track.MetadataSource = ""
		track.ExternalIDs = map[string]string{}
		if previous.ExternalID != "" {
			track.Version = 0
		}
		names := meta.Artists
		if len(names) == 0 {
			names = []string{domain.UnknownArtistName}
		}
		for _, name := range names {
			a := h.findOrCreateArtist(r.Context(), name, "", "")
			if a == nil {
				writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateArtists)
				return
			}
			replaceArtists = append(replaceArtists, &domain.TrackArtist{ArtistID: a.ID, Artist: a, Role: "performer", SortOrder: len(replaceArtists)})
		}
		album, err := h.entities.FindOrCreateAlbum(r.Context(), "", "", meta.Album, replaceArtists[0].ArtistID, meta.Year, meta.Genre, "")
		if err != nil {
			logger.Error("[metadata] prepare local album: %v", err)
			writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateAlbum)
			return
		}
		replaceAlbums = []*domain.TrackAlbum{{AlbumID: album.ID, Album: album, TrackNumber: meta.TrackNumber, DiscNumber: meta.DiscNumber}}
		track.Title, track.TitleSource = scanner.SelectTrackTitle(meta, nil, replaceArtists, album.Title)
		if err := h.trackRepo.CommitReidentification(r.Context(), track, &previous, replaceArtists, replaceAlbums, cacheUserID); err != nil {
			logger.Error("[metadata] reidentify (no-match) update error: %v", err)
			writeCodedError(w, http.StatusInternalServerError, domain.ErrMetaUpdateTrack)
			return
		}
		if previous.ExternalID != "" {
			if err := h.reResolveVersions(r.Context(), track.LibraryID, previous.ExternalID, "", track.ID, previous.MetadataSource); err != nil {
				logger.Error("[metadata] reidentify refresh old versions: %v", err)
			}
		}
		if album.CoverImageID == nil && album.Title != domain.UnknownAlbumName && h.covers != nil {
			if err := h.covers.BackfillAlbumCover(r.Context(), album, false); err != nil {
				logger.Info("[metadata] reidentify backfill cover for %s: %v", album.ID, err)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func hasKnownPerformer(artists []*domain.TrackArtist) bool {
	for _, link := range artists {
		if link.Role == "performer" && link.Artist != nil && link.Artist.Name != "" && link.Artist.Name != domain.UnknownArtistName {
			return true
		}
	}
	return false
}

func (h *MetadataHandler) resolveReidentifiedAlbum(ctx context.Context, enrichment *metadata.EnrichmentResult, artists []*domain.TrackArtist) (*domain.Album, error) {
	var artistID string
	for _, link := range artists {
		if link.Role == "performer" {
			artistID = link.ArtistID
			break
		}
	}
	if artistID == "" {
		artist, err := h.entities.FindOrCreateArtist(ctx, "", "", domain.UnknownArtistName, "")
		if err != nil {
			return nil, err
		}
		artistID = artist.ID
	}
	return h.entities.FindOrCreateAlbum(ctx, enrichment.Source, enrichment.AlbumExternalID, enrichment.Album, artistID, enrichment.Year, enrichment.Genre, enrichment.AlbumCountry)
}

func (h *MetadataHandler) SearchArtist(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaNameRequired)
		return
	}
	source := utils.NormalizeSource(req.Source)
	reg := h.newRegistry(r.Context())

	var result []port.ArtistSearchResult
	for _, s := range reg.Sources() {
		if source != "" && s.Name() != source {
			continue
		}
		artists, err := s.SearchArtists(r.Context(), req.Name)
		if err != nil {
			logger.Error("[metadata] SearchArtist %s error: %v", s.Name(), err)
			continue
		}
		result = append(result, artists...)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"artists": result})
}

func (h *MetadataHandler) SearchRelease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrMetaNameRequired)
		return
	}
	source := utils.NormalizeSource(req.Source)
	reg := h.newRegistry(r.Context())

	result := []port.ReleaseSearchResult{{
		Title:  req.Name,
		Source: "",
	}}
	for _, s := range reg.Sources() {
		if source != "" && s.Name() != source {
			continue
		}
		releases, err := s.SearchReleases(r.Context(), req.Name)
		if err != nil {
			logger.Error("[metadata] SearchRelease %s error: %v", s.Name(), err)
			continue
		}
		result = append(result, releases...)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"releases": result})
}

func (h *MetadataHandler) buildTrackArtists(ctx context.Context, trackID string) []map[string]interface{} {
	tas, err := h.trackRepo.LoadTrackArtists(ctx, trackID)
	if err != nil || len(tas) == 0 {
		return []map[string]interface{}{}
	}
	result := make([]map[string]interface{}, len(tas))
	for i, ta := range tas {
		entry := map[string]interface{}{
			"artist_id": ta.ArtistID,
			"role":      ta.Role,
		}
		if ta.Artist != nil {
			entry["name"] = ta.Artist.Name
			entry["external_id"] = ta.Artist.ExternalID
			entry["source"] = ta.Artist.MetadataSource
		}
		result[i] = entry
	}
	return result
}

func (h *MetadataHandler) buildTrackAlbums(ctx context.Context, track *domain.Track) []map[string]interface{} {
	tals, err := h.trackRepo.LoadTrackAlbums(ctx, track.ID)
	if err != nil || len(tals) == 0 {
		return []map[string]interface{}{}
	}
	result := make([]map[string]interface{}, len(tals))
	for i, tal := range tals {
		entry := map[string]interface{}{
			"id":          tal.AlbumID,
			"track":       tal.TrackNumber,
			"disc_number": tal.DiscNumber,
		}
		if tal.Album != nil {
			entry["title"] = tal.Album.Title
			entry["external_id"] = tal.Album.ExternalID
			entry["source"] = tal.Album.MetadataSource
			entry["year"] = tal.Album.Year
			if tal.Album.Genre != "" {
				entry["genre"] = tal.Album.Genre
			}
		}
		result[i] = entry
	}
	return result
}

func (h *MetadataHandler) findOrCreateArtist(ctx context.Context, name string, externalID, source string) *domain.Artist {
	// Resolve through the shared cross-source chain (primary ID → alias →
	// normalized name → create).
	a, err := h.entities.FindOrCreateArtist(ctx, source, externalID, name, "")
	if err != nil {
		return nil
	}

	// Backfill country from the source when the artist has an external ID
	// but no country yet.
	if externalID != "" && a.Country == "" && source != "" {
		for _, s := range h.newRegistry(ctx).Sources() {
			if s.Name() != source {
				continue
			}
			detail, err := s.LookupArtist(ctx, externalID)
			if err != nil {
				logger.Error("[metadata] LookupArtist %s error: %v", source, err)
				break
			}
			if detail != nil && detail.Country != "" {
				a.Country = detail.Country
				h.artistRepo.Update(ctx, a)
			}
			break
		}
	}
	return a
}

func (h *MetadataHandler) ListSources(w http.ResponseWriter, r *http.Request) {
	platformSources := h.platformSources(r.Context())
	var sources []map[string]string
	for _, s := range metadata.BuildRegistry(platformSources...).Sources() {
		sources = append(sources, map[string]string{"name": s.Name(), "label": s.Label()})
	}
	// Saved references remain filterable even when their provider is disabled.
	filterSources := make([]map[string]string, 0, len(platformSources))
	for _, s := range platformSources {
		filterSources = append(filterSources, map[string]string{"name": s.Name(), "label": s.Label()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": sources, "filter_sources": filterSources})
}

func sourceOrDefaultSource(s string) string {
	if s == "" {
		return utils.DefaultSource
	}
	return s
}

// sourceMatches reports whether two metadata source values are the same,
// treating an empty value as the default source.
func sourceMatches(a, b string) bool {
	return sourceOrDefaultSource(a) == sourceOrDefaultSource(b)
}

func isValidSource(s string, reg *metadata.Registry) bool {
	if s == "" {
		return false
	}
	for _, src := range reg.Sources() {
		if src.Name() == s {
			return true
		}
	}
	return false
}

// reResolveVersions updates both groups after a track changes external identity.
func (h *MetadataHandler) reResolveVersions(ctx context.Context, libraryID, oldExtID, newExtID, trackID, oldSource string) error {
	// The previous source may have been empty on legacy rows; normalize it
	// the same way the new source is normalized below.
	oldSource = sourceOrDefaultSource(oldSource)
	newSource, err := h.trackSource(ctx, trackID)
	if err != nil {
		return fmt.Errorf("read source for %s: %w", trackID, err)
	}
	if oldExtID != "" {
		// Remove the moved track even if enough members remain to keep the old group.
		if _, err := h.db.ExecContext(ctx, `DELETE FROM track_version_groups WHERE metadata_source = $1 AND external_id = $2 AND library_id = $3 AND track_id = $4`, oldSource, oldExtID, libraryID, trackID); err != nil {
			return fmt.Errorf("detach from old version group: %w", err)
		}
		ids := h.externalIDGroupIDs(ctx, oldSource, oldExtID, libraryID)
		if len(ids) < 2 {
			for _, id := range ids {
				if _, err := h.db.ExecContext(ctx, `UPDATE tracks SET version = 0 WHERE id = $1`, id); err != nil {
					return fmt.Errorf("reset version for %s: %w", id, err)
				}
			}
			if _, err := h.db.ExecContext(ctx, `DELETE FROM track_version_groups WHERE metadata_source = $1 AND external_id = $2 AND library_id = $3`, oldSource, oldExtID, libraryID); err != nil {
				return fmt.Errorf("delete old version group: %w", err)
			}
		} else {
			if err := h.renumberGroup(ctx, oldSource, ids, oldExtID, libraryID); err != nil {
				return fmt.Errorf("renumber old group %s/%s: %w", oldSource, oldExtID, err)
			}
		}
	}

	if newExtID == "" {
		return nil
	}
	ids := h.externalIDGroupIDs(ctx, newSource, newExtID, libraryID)
	if len(ids) >= 2 {
		if err := h.renumberGroup(ctx, newSource, ids, newExtID, libraryID); err != nil {
			return fmt.Errorf("renumber new group %s/%s: %w", newSource, newExtID, err)
		}
	} else if len(ids) == 1 {
		// Single track with this external id: reset version so it shows
		// in the main list instead of being hidden as a secondary version.
		if _, err := h.db.ExecContext(ctx, `UPDATE tracks SET version = 0 WHERE id = $1`, ids[0]); err != nil {
			return fmt.Errorf("reset version for %s: %w", ids[0], err)
		}
	}
	return nil
}

// trackSource reads the metadata source of a track. A missing track is not
// an error at this point; the value defaults to musicbrainz on empty.
func (h *MetadataHandler) trackSource(ctx context.Context, trackID string) (string, error) {
	var source string
	if err := h.db.QueryRowContext(ctx, `SELECT metadata_source FROM tracks WHERE id = $1`, trackID).Scan(&source); err != nil {
		return "", err
	}
	return sourceOrDefaultSource(source), nil
}

func (h *MetadataHandler) externalIDGroupIDs(ctx context.Context, source, externalID, libraryID string) []string {
	rows, err := h.db.QueryContext(ctx,
		`SELECT id FROM tracks WHERE metadata_source = $1 AND external_id = $2 AND library_id = $3 ORDER BY
		 CASE file_format
		 WHEN 'flac' THEN 0 WHEN 'alac' THEN 1 WHEN 'wav' THEN 2
		 WHEN 'aiff' THEN 3 WHEN 'mp3' THEN 4 WHEN 'aac' THEN 5
		 WHEN 'ogg' THEN 6 WHEN 'opus' THEN 7 ELSE 8 END,
		 bit_rate DESC, file_path`, source, externalID, libraryID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	return ids
}

func (h *MetadataHandler) renumberGroup(ctx context.Context, source string, ids []string, externalID, libraryID string) error {
	if len(ids) == 0 {
		return nil
	}

	infoMap, err := h.loadVersionTrackInfos(ctx, ids)
	if err != nil {
		return fmt.Errorf("load version track infos: %w", err)
	}

	updates := make([]scanner.VersionUpdate, 0, len(ids))
	inserts := make([]scanner.VersionGroupInsert, 0, len(ids))

	for i, id := range ids {
		version := 1
		if i > 0 {
			version = i + 1
		}
		info, ok := infoMap[id]
		label := ""
		if ok {
			label = info.VersionLabel
		}
		if label == "" {
			if ok {
				label = scanner.ExtractVersionLabelFromInfo(info)
			} else {
				label, err = scanner.ExtractVersionLabel(ctx, h.db, id)
				if err != nil {
					return fmt.Errorf("fallback version label for %s: %w", id, err)
				}
			}
		}
		updates = append(updates, scanner.VersionUpdate{ID: id, Version: version, Label: label})
		inserts = append(inserts, scanner.VersionGroupInsert{Source: source, ExternalID: externalID, LibraryID: libraryID, TrackID: id})
	}

	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if err := scanner.BatchUpdateVersionLabels(ctx, tx, updates); err != nil {
		return fmt.Errorf("batch update version labels: %w", err)
	}
	if err := scanner.BatchInsertVersionGroups(ctx, tx, inserts); err != nil {
		return fmt.Errorf("batch insert version groups: %w", err)
	}

	return tx.Commit()
}

func (h *MetadataHandler) loadVersionTrackInfos(ctx context.Context, ids []string) (map[string]scanner.TrackVersionInfo, error) {
	rows, err := h.db.QueryContext(ctx,
		`SELECT t.id, t.file_path, t.file_format, t.bit_rate, t.title, COALESCE(t.version_label, ''),
		        COALESCE((SELECT string_agg(a2.name, ',' ORDER BY ta2.sort_order)
		                  FROM track_artists ta2 JOIN artists a2 ON a2.id = ta2.artist_id
		                  WHERE ta2.track_id = t.id), ''),
			        COALESCE((SELECT al.title FROM track_albums tal JOIN albums al ON al.id = tal.album_id WHERE tal.track_id = t.id ORDER BY tal.sort_order NULLS LAST, tal.disc_number, tal.track_number, tal.album_id LIMIT 1), '')
		 FROM tracks t WHERE t.id = ANY($1)`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	infoMap := make(map[string]scanner.TrackVersionInfo, len(ids))
	for rows.Next() {
		var info scanner.TrackVersionInfo
		if err := rows.Scan(&info.ID, &info.FilePath, &info.FileFormat, &info.BitRate, &info.Title, &info.VersionLabel, &info.Artist, &info.Album); err != nil {
			return nil, fmt.Errorf("scan version track info: %w", err)
		}
		infoMap[info.ID] = info
	}
	return infoMap, rows.Err()
}
