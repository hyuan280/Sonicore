package rest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/lyrics"
	"github.com/sonicore/server/internal/infrastructure/repository"
)

type LyricsHandler struct {
	LibraryEdits LibraryEditGate
	lyricsStore  *lyrics.Store
	trackRepo    *repository.TrackRepo
	perm         *middleware.PermissionChecker
}

func NewLyricsHandler(db *sql.DB, lyricsStore *lyrics.Store) *LyricsHandler {
	return &LyricsHandler{
		lyricsStore: lyricsStore,
		trackRepo:   repository.NewTrackRepo(db),
		perm:        middleware.NewPermissionChecker(db),
	}
}

func (h *LyricsHandler) GetLyrics(w http.ResponseWriter, r *http.Request) {
	track := h.findTrack(w, r, r.URL.Query().Get("trackid"))
	if track == nil {
		return
	}
	role, err := h.perm.LibraryRole(r.Context(), track.LibraryID, middleware.GetUserID(r.Context()))
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	if !middleware.RoleAllows(role, middleware.RoleViewer) {
		writeCodedError(w, http.StatusForbidden, domain.ErrAuthInsufficientPerms)
		return
	}
	var text, format string
	var mask int
	var readFailed bool
	for priority := range lyricsSlots {
		if track.Mask&lyrics.PriorityBit(priority) == 0 {
			continue
		}
		content, slotFormat, err := h.lyricsStore.ReadSlot(track.LibraryID, track.ID, priority)
		if err == nil {
			mask |= lyrics.PriorityBit(priority)
			text, format = content, slotFormat
		} else if !os.IsNotExist(err) {
			readFailed = true
		}
	}
	if mask == 0 && readFailed {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"lyrics":        text,
		"format":        format,
		"lyrics_mask":   mask,
		"lyrics_offset": track.Offset,
	})
}

const maxUserLyricsBytes = 256 * 1024

var lyricsSlots = []string{"embedded", "sidecar", "network", "user"}

type lyricsSlot struct {
	Source string `json:"source"`
	Lyrics string `json:"lyrics"`
	Format string `json:"format"`
	Error  string `json:"error,omitempty"`
}

type lyricsSlotsResponse struct {
	Slots        []lyricsSlot `json:"slots"`
	ActiveSource string       `json:"active_source"`
	CanWrite     bool         `json:"can_write"`
}

func (h *LyricsHandler) findTrack(w http.ResponseWriter, r *http.Request, trackID string) *repository.TrackLyrics {
	if middleware.GetUserID(r.Context()) == "" {
		writeCodedError(w, http.StatusUnauthorized, domain.ErrUnauthorized)
		return nil
	}
	if trackID == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLyricsTrackIDRequired)
		return nil
	}
	track, err := h.trackRepo.FindLyrics(r.Context(), trackID)
	if errors.Is(err, sql.ErrNoRows) {
		writeCodedError(w, http.StatusNotFound, domain.ErrMetaTrackNotFound)
		return nil
	}
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return nil
	}
	return &track
}

func (h *LyricsHandler) managedTrack(w http.ResponseWriter, r *http.Request, trackID string, requireWrite bool) (*repository.TrackLyrics, bool) {
	track := h.findTrack(w, r, trackID)
	if track == nil {
		return nil, false
	}
	if middleware.CanManageTrackMetadata(r.Context()) {
		return track, true
	}
	role, err := h.perm.LibraryRole(r.Context(), track.LibraryID, middleware.GetUserID(r.Context()))
	if err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return nil, false
	}
	switch role {
	case middleware.RoleOwner, middleware.RoleAdmin, middleware.RoleContributor:
		return track, true
	case middleware.RoleViewer:
		if !requireWrite {
			return track, false
		}
	}
	writeCodedError(w, http.StatusForbidden, domain.ErrAuthInsufficientPerms)
	return nil, false
}

func (h *LyricsHandler) GetSlots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	track, canWrite := h.managedTrack(w, r, r.URL.Query().Get("trackid"), false)
	if track == nil {
		return
	}
	resp := lyricsSlotsResponse{Slots: make([]lyricsSlot, 0, len(lyricsSlots)), CanWrite: canWrite}
	for priority, source := range lyricsSlots {
		slot := lyricsSlot{Source: source}
		if track.Mask&lyrics.PriorityBit(priority) != 0 {
			content, format, err := h.lyricsStore.ReadSlotBounded(track.LibraryID, track.ID, priority, maxUserLyricsBytes)
			if err == nil {
				resp.ActiveSource = source
				if validLyricsContent(content) {
					slot.Lyrics, slot.Format = content, format
				} else {
					slot.Error = "invalid_content"
				}
			} else if errors.Is(err, lyrics.ErrTooLarge) {
				slot.Error = "invalid_content"
				resp.ActiveSource = source
			} else if !os.IsNotExist(err) {
				slot.Error = "read_failed"
			}
		}
		resp.Slots = append(resp.Slots, slot)
	}
	writeJSON(w, http.StatusOK, resp)
}

func validLyricsContent(content string) bool {
	return len(content) <= maxUserLyricsBytes && strings.TrimSpace(content) != "" &&
		utf8.ValidString(content) && !strings.ContainsRune(content, 0)
}

type strictLyrics string

func (s *strictLyrics) UnmarshalJSON(raw []byte) error {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	for i := 1; i+1 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		// JSON syntax was checked above, so this escape has four hex digits.
		unit, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if unit >= 0xdc00 && unit <= 0xdfff {
			return errors.New("unpaired Unicode surrogate in lyrics")
		}
		if unit >= 0xd800 && unit <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return errors.New("unpaired Unicode surrogate in lyrics")
			}
			low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return errors.New("unpaired Unicode surrogate in lyrics")
			}
			i += 6
		}
	}
	*s = strictLyrics(value)
	return nil
}

func (h *LyricsHandler) SaveUserLyrics(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TrackID string        `json:"trackid"`
		Lyrics  *strictLyrics `json:"lyrics"`
		Source  *string       `json:"source"`
		Format  string        `json:"format"`
	}
	// Allow for JSON escaping of the full text while still bounding the body.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 6*maxUserLyricsBytes+4096))
	if err != nil || !utf8.Valid(body) {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&req); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || (req.Lyrics == nil) == (req.Source == nil) {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	track, _ := h.managedTrack(w, r, req.TrackID, true)
	if track == nil {
		return
	}
	release := beginLibraryEdit(w, h.LibraryEdits, track.LibraryID)
	if release == nil {
		return
	}
	defer release()
	if h.LibraryEdits != nil {
		track, _ = h.managedTrack(w, r, req.TrackID, true)
		if track == nil {
			return
		}
	}
	var content, format string
	if req.Lyrics != nil {
		content = strings.TrimPrefix(string(*req.Lyrics), "\uFEFF")
		format = req.Format
		if format != "txt" && format != "lrc" {
			writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
			return
		}
	} else {
		priority := -1
		for i, source := range lyricsSlots[:lyrics.PriorityUser] {
			if source == *req.Source {
				priority = i
				break
			}
		}
		if priority < 0 || req.Format != "" {
			writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
			return
		}
		if track.Mask&lyrics.PriorityBit(priority) == 0 {
			writeCodedError(w, http.StatusNotFound, domain.ErrLyricsSourceMissing)
			return
		}
		var err error
		content, format, err = h.lyricsStore.ReadSlotBounded(track.LibraryID, track.ID, priority, maxUserLyricsBytes)
		if os.IsNotExist(err) {
			writeCodedError(w, http.StatusNotFound, domain.ErrLyricsSourceMissing)
			return
		}
		if errors.Is(err, lyrics.ErrTooLarge) {
			writeCodedError(w, http.StatusBadRequest, domain.ErrLyricsInvalidContent)
			return
		}
		if err != nil {
			writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
			return
		}
	}

	if !validLyricsContent(content) {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLyricsInvalidContent)
		return
	}
	added := false
	err = h.lyricsStore.SaveUser(r.Context(), track.LibraryID, track.ID, content, format, lyrics.UserPublication{
		Check: func() error {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			return h.trackRepo.CheckLyricsTrack(ctx, track.ID)
		},
		Register: func() error {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			var err error
			added, err = h.trackRepo.MarkUserLyrics(ctx, track.ID)
			return err
		},
		Rollback: func() error {
			if !added {
				return nil
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			return h.trackRepo.UnmarkUserLyrics(ctx, track.ID)
		},
	})
	if errors.Is(err, sql.ErrNoRows) {
		writeCodedError(w, http.StatusNotFound, domain.ErrMetaTrackNotFound)
		return
	}
	if err != nil {
		logger.Error("[lyrics] publish user lyrics for %s: %v", track.ID, err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type updateLyricsReq struct {
	TrackID string  `json:"trackid"`
	Offset  float64 `json:"offset"`
}

func (h *LyricsHandler) UpdateLyrics(w http.ResponseWriter, r *http.Request) {
	var req updateLyricsReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	if req.TrackID == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLyricsTrackIDRequired)
		return
	}

	track, _ := h.managedTrack(w, r, req.TrackID, true)
	if track == nil {
		return
	}
	release := beginLibraryEdit(w, h.LibraryEdits, track.LibraryID)
	if release == nil {
		return
	}
	defer release()
	if h.LibraryEdits != nil {
		if track, _ = h.managedTrack(w, r, req.TrackID, true); track == nil {
			return
		}
	}

	if err := h.trackRepo.UpdateLyricsOffset(r.Context(), req.TrackID, req.Offset); err != nil {
		writeCodedError(w, http.StatusInternalServerError, domain.ErrLyricsUpdateOffsetFailed)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"lyrics_offset": req.Offset,
	})
}
