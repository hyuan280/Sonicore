package rest

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/sonicore/server/internal/api/ws"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/player"
	"github.com/sonicore/server/internal/infrastructure/repository"
)

type JukeboxHandler struct {
	db              *sql.DB
	manager         *player.EngineManager
	jukeboxRepo     *repository.JukeboxRepo
	audioDeviceRepo *repository.AudioDeviceRepo
	trackRepo       *repository.TrackRepo
	heatRepo        jukeboxHeatRecorder
	wsHub           *ws.Hub

	// jbActive holds the in-flight listen per engine. Heat is only awarded when
	// a listen is finalized (track change or stop), based on how long the track
	// actually played, so starting or skipping a track earns nothing.
	jbMu     sync.Mutex
	jbActive map[string]jukeboxListen
}

// jukeboxHeatRecorder is the subset of the heat repository used by jukebox
// playback, kept as an interface so the play accounting is unit testable.
type jukeboxHeatRecorder interface {
	CountPlay(ctx context.Context, trackID, userID, session string, countPlay, countComplete bool) (bool, error)
}

// jukeboxListen is the playback accounting state for one engine.
type jukeboxListen struct {
	epoch    uint64
	trackID  string
	duration float64
	start    time.Time
}

func NewJukeboxHandler(db *sql.DB, manager *player.EngineManager, wsHub *ws.Hub) *JukeboxHandler {
	return &JukeboxHandler{
		db:              db,
		manager:         manager,
		jukeboxRepo:     repository.NewJukeboxRepo(db),
		audioDeviceRepo: repository.NewAudioDeviceRepo(db),
		trackRepo:       repository.NewTrackRepo(db),
		heatRepo:        repository.NewHeatRepo(db),
		wsHub:           wsHub,
		jbActive:        make(map[string]jukeboxListen),
	}
}

func (h *JukeboxHandler) getLibPaths(ctx context.Context) map[string]string {
	out := make(map[string]string)
	rows, err := h.db.QueryContext(ctx, "SELECT id, path FROM libraries")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err == nil {
			out[id] = path
		}
	}
	return out
}

func (h *JukeboxHandler) getOrCreateEngine(id, deviceID, driver string) (*player.Engine, bool) {
	eng, created := h.manager.GetOrCreate(id, deviceID, driver, func(trackID string) (*player.TrackInfo, error) {
		track, err := h.trackRepo.FindByID(context.Background(), trackID)
		if err != nil {
			logger.Error("[jukebox] resolve failed: id=%q err=%v", trackID, err)
			return nil, err
		}
		logger.Info("[jukebox] resolved: id=%q path=%q lib=%q", trackID, track.FilePath, track.LibraryID)
		info := &player.TrackInfo{
			ID:        track.ID,
			Title:     track.Title,
			FilePath:  track.FilePath,
			Duration:  track.Duration,
			LibraryID: track.LibraryID,
		}
		if track.Artist != nil {
			info.Artist = track.Artist.Name
		}
		return info, nil
	})
	if created {
		// A rebuilt engine restarts PlayEpoch at zero, so drop any in-flight
		// listen accounting for the previous instance; otherwise a stale epoch
		// could suppress the new engine's first play.
		h.jbMu.Lock()
		delete(h.jbActive, id)
		h.jbMu.Unlock()
	}
	return eng, created
}

func (h *JukeboxHandler) wireEngine(eng *player.Engine) {
	eng.OnChange(func(s player.Status) {
		h.wsHub.Broadcast("jukebox:"+eng.ID(), map[string]interface{}{
			"event":  "state_change",
			"status": s,
		})

		go func() {
			if err := h.jukeboxRepo.SaveState(context.Background(), eng.ID(),
				s.Queue, s.QueueIdx, s.ShuffleOrder, s.ShuffleIdx,
				string(s.PlayMode), s.Volume); err != nil {
				logger.Error("[jukebox] save state error: %v", err)
			}
		}()

		h.trackJukeboxPlay(eng.ID(), s)
	})
}

// trackJukeboxPlay advances the per-engine listen accounting and finalizes the
// previous listen when the engine stops or moves to another playback instance.
// Only finalized listens are recorded, and only if they actually played long
// enough (see recordJukeboxListen), so rapidly calling play/next/prev cannot
// farm heat.
func (h *JukeboxHandler) trackJukeboxPlay(engID string, s player.Status) {
	h.jbMu.Lock()
	prev, hasPrev := h.jbActive[engID]
	var finalize *jukeboxListen
	switch {
	// Stop/Next-at-end/ClearQueue leave the engine non-playing but may keep
	// current set and the epoch unchanged, so state (not just a nil track) has
	// to signal the end of a listen. Finalizing here also stops the wall-clock
	// played time from including idle time after playback stopped.
	case s.Track == nil || s.State != player.StatePlaying:
		if hasPrev {
			finalize = &prev
			delete(h.jbActive, engID)
		}
	case !hasPrev || prev.epoch != s.PlayEpoch:
		if hasPrev {
			finalize = &prev
		}
		h.jbActive[engID] = jukeboxListen{
			epoch:    s.PlayEpoch,
			trackID:  s.Track.ID,
			duration: s.Track.Duration,
			start:    time.Now(),
		}
	}
	h.jbMu.Unlock()

	if finalize == nil {
		return
	}
	// Recording is async: OnChange runs inside Engine.Play() before ffplay
	// starts, so the accounting must not block playback or the broadcast.
	go h.recordJukeboxListen(*finalize)
}

func (h *JukeboxHandler) recordJukeboxListen(l jukeboxListen) {
	played := time.Since(l.start).Seconds()
	play := domain.HeatQualifiesForListened(played, l.duration)
	complete := domain.HeatListenedIsComplete(played, l.duration)
	if !play && !complete {
		return
	}
	token := domain.NewID()
	if _, err := h.heatRepo.CountPlay(context.Background(), l.trackID, "", token, play, complete); err != nil {
		logger.Error("[heat] jukebox play failed: %v", err)
	}
}

func (h *JukeboxHandler) ensureEngine(ctx context.Context, id string) (*player.Engine, error) {
	j, err := h.jukeboxRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	eng, newEngine := h.getOrCreateEngine(id, j.DeviceID, j.DeviceDriver)
	h.wireEngine(eng)
	eng.SetPathMapping(j.PathMapping, h.getLibPaths(ctx))
	if newEngine {
		eng.RestoreState(j.Queue, j.QueueIdx, j.ShuffleOrder, j.ShuffleIdx, j.PlayMode, j.Volume)
		go eng.SyncVolume()
	}
	return eng, nil
}

// ---- CRUD ----

func (h *JukeboxHandler) List(w http.ResponseWriter, r *http.Request) {
	list, err := h.jukeboxRepo.List(r.Context())
	if err != nil {
		logger.Error("[jukebox] List failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}

	type summary struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		DeviceName string `json:"device_name"`
		IsPlaying  bool   `json:"is_playing"`
	}
	result := make([]summary, 0, len(list))
	for _, j := range list {
		isPlaying := false
		if eng := h.manager.Get(j.ID); eng != nil {
			status := eng.Status()
			isPlaying = status.State == player.StatePlaying
		} else {
			// First access after restart — create engine to get actual state
			if eng, err := h.ensureEngine(r.Context(), j.ID); err == nil {
				status := eng.Status()
				isPlaying = status.State == player.StatePlaying
			}
		}
		result = append(result, summary{
			ID:         j.ID,
			Name:       j.Name,
			DeviceName: j.DeviceName,
			IsPlaying:  isPlaying,
		})
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"jukeboxes": result})
}

func (h *JukeboxHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name           string `json:"name"`
		DeviceID       string `json:"device_id"`
		DeviceConfigID string `json:"device_config_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	if req.Name == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrJbxNameRequired)
		return
	}

	j := &domain.Jukebox{
		ID:       domain.NewID(),
		Name:     req.Name,
		Volume:   0.8,
		PlayMode: "normal",
	}

	if req.DeviceConfigID != "" {
		devCfg, err := h.audioDeviceRepo.GetByID(r.Context(), req.DeviceConfigID)
		if err != nil {
			writeCodedError(w, http.StatusBadRequest, domain.ErrJbxDeviceNotFound)
			return
		}
		// check if already bound
		if bound, _ := h.audioDeviceRepo.GetBoundJukebox(r.Context(), req.DeviceConfigID); bound != "" {
			writeCodedError(w, http.StatusConflict, domain.ErrJbxDeviceBound)
			return
		}
		j.DeviceConfigID = req.DeviceConfigID
		j.DeviceID = devCfg.DeviceID
		j.DeviceName = devCfg.Name
		j.DeviceDriver = devCfg.Driver
	} else if req.DeviceID != "" {
		j.DeviceID = req.DeviceID
		j.DeviceName = req.DeviceID
	} else {
		j.DeviceID = "default"
		j.DeviceName = "System Default"
	}

	if err := h.jukeboxRepo.Create(r.Context(), j); err != nil {
		logger.Error("[jukebox] Create failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrJbxCreateFailed)
		return
	}

	if j.DeviceID != "" {
		eng, _ := h.getOrCreateEngine(j.ID, j.DeviceID, j.DeviceDriver)
		h.wireEngine(eng)
		go eng.SyncVolume()
	}

	writeJSON(w, http.StatusCreated, j)
}

func (h *JukeboxHandler) Get(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	j, err := h.jukeboxRepo.GetByID(r.Context(), id)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"id":           j.ID,
		"name":         j.Name,
		"device_name":  j.DeviceName,
		"device_id":    j.DeviceID,
		"volume":       j.Volume,
		"play_mode":    j.PlayMode,
		"path_mapping": j.PathMapping,
	})
}

func (h *JukeboxHandler) Update(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	j, err := h.jukeboxRepo.GetByID(r.Context(), id)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}

	var req struct {
		Name     *string `json:"name"`
		DeviceID *string `json:"device_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	if req.Name != nil {
		j.Name = *req.Name
	}
	if req.DeviceID != nil {
		j.DeviceID = *req.DeviceID
		for _, d := range player.DetectAudioDevices() {
			if d.ID == *req.DeviceID {
				j.DeviceName = d.Name
				break
			}
		}
	}

	if err := h.jukeboxRepo.Update(r.Context(), j); err != nil {
		logger.Error("[jukebox] Update failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrJbxUpdateFailed)
		return
	}

	h.manager.Remove(id)
	eng, _ := h.getOrCreateEngine(id, j.DeviceID, j.DeviceDriver)
	h.wireEngine(eng)
	go eng.SyncVolume()

	writeJSON(w, http.StatusOK, j)
}

func (h *JukeboxHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if err := h.jukeboxRepo.Delete(r.Context(), id); err != nil {
		logger.Error("[jukebox] Delete failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrJbxDeleteFailed)
		return
	}
	h.manager.Remove(id)
	h.jbMu.Lock()
	delete(h.jbActive, id)
	h.jbMu.Unlock()
	writeJSON(w, http.StatusNoContent, nil)
}

// ---- Playback ----

func (h *JukeboxHandler) Status(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) Play(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	trackID := mux.Vars(r)["trackId"]

	eng, err := h.ensureEngine(r.Context(), id)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}

	track, err := h.trackRepo.FindByID(r.Context(), trackID)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrUserTrackNotFound)
		return
	}

	info := &player.TrackInfo{
		ID:        track.ID,
		Title:     track.Title,
		FilePath:  track.FilePath,
		Duration:  track.Duration,
		LibraryID: track.LibraryID,
	}
	if track.Artist != nil {
		info.Artist = track.Artist.Name
	}

	if err := eng.Play(track.ID, info); err != nil {
		logger.Error("[jukebox] Play failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}

	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) Stop(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	eng.Stop()
	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) Next(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	eng.Next()
	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) Prev(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	eng.Prev()
	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) Volume(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	var req struct {
		Volume float64 `json:"volume"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	eng.SetVolume(req.Volume)
	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) PlayMode(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	eng, err := h.ensureEngine(r.Context(), id)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	eng.SetPlayMode(player.PlayMode(req.Mode))

	if j, err := h.jukeboxRepo.GetByID(r.Context(), id); err == nil {
		j.PlayMode = req.Mode
		h.jukeboxRepo.Update(r.Context(), j)
	}

	writeJSON(w, http.StatusOK, eng.Status())
}

// ---- Queue ----

func (h *JukeboxHandler) Queue(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]

	switch r.Method {
	case http.MethodGet:
		eng, err := h.ensureEngine(r.Context(), id)
		if err != nil {
			writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
			return
		}
		writeJSON(w, http.StatusOK, eng.Status())

	case http.MethodPost:
		eng, err := h.ensureEngine(r.Context(), id)
		if err != nil {
			writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
			return
		}

		var req struct {
			TrackIDs []string `json:"track_ids"`
			PlayNow  bool     `json:"play_now"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
			return
		}
		eng.AddToQueue(req.TrackIDs)
		if req.PlayNow && len(req.TrackIDs) > 0 {
			writeJSON(w, http.StatusOK, map[string]string{"status": "queued", "auto_play": "pending"})
		} else {
			writeJSON(w, http.StatusOK, map[string]string{"status": "queued"})
		}

	case http.MethodDelete:
		eng, err := h.ensureEngine(r.Context(), id)
		if err != nil {
			writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
			return
		}
		eng.ClearQueue()
		writeJSON(w, http.StatusOK, eng.Status())

	default:
		writeCodedError(w, http.StatusMethodNotAllowed, domain.ErrJbxMethodNotAllowed)
	}
}

func (h *JukeboxHandler) RemoveFromQueue(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	idxStr := mux.Vars(r)["index"]
	idx, _ := strconv.Atoi(idxStr)
	eng.RemoveFromQueue(idx)
	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) Shuffle(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}
	eng.Shuffle()
	writeJSON(w, http.StatusOK, eng.Status())
}

func (h *JukeboxHandler) SetQueue(w http.ResponseWriter, r *http.Request) {
	eng, err := h.ensureEngine(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxNotFound)
		return
	}

	var req struct {
		TrackIDs []string `json:"track_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	eng.SetQueue(req.TrackIDs)
	writeJSON(w, http.StatusOK, map[string]string{"status": "queue set"})
}

// ---- Audio Devices ----

func (h *JukeboxHandler) AudioDevices(w http.ResponseWriter, r *http.Request) {
	devices := player.DetectAudioDevices()
	writeJSON(w, http.StatusOK, map[string]interface{}{"devices": devices})
}

func (h *JukeboxHandler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	var req struct {
		PathMapping map[string]string `json:"path_mapping"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}

	// clean empty destination paths
	for k, v := range req.PathMapping {
		if strings.TrimSpace(v) == "" {
			delete(req.PathMapping, k)
		}
	}

	if err := h.jukeboxRepo.UpdateSettings(r.Context(), id, req.PathMapping); err != nil {
		logger.Error("[jukebox] Update settings failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrJbxUpdateFailed)
		return
	}

	if eng := h.manager.Get(id); eng != nil {
		eng.SetPathMapping(req.PathMapping, h.getLibPaths(r.Context()))
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- Audio Device Configs ----

func (h *JukeboxHandler) ListDeviceConfigs(w http.ResponseWriter, r *http.Request) {
	list, err := h.audioDeviceRepo.List(r.Context())
	if err != nil {
		logger.Error("[jukebox] List device configs failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrJbxListDevicesFailed)
		return
	}
	if list == nil {
		list = []*domain.AudioDeviceConfig{}
	}

	type deviceWithBound struct {
		*domain.AudioDeviceConfig
		BoundJukebox string `json:"bound_jukebox,omitempty"`
	}
	result := make([]deviceWithBound, len(list))
	for i, d := range list {
		b := deviceWithBound{AudioDeviceConfig: d}
		if jbxID, err := h.audioDeviceRepo.GetBoundJukebox(r.Context(), d.ID); err == nil && jbxID != "" {
			if jbx, err := h.jukeboxRepo.GetByID(r.Context(), jbxID); err == nil {
				b.BoundJukebox = jbx.Name
			}
		}
		result[i] = b
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"devices": result})
}

func (h *JukeboxHandler) ListAvailableDeviceConfigs(w http.ResponseWriter, r *http.Request) {
	list, err := h.audioDeviceRepo.ListAvailable(r.Context())
	if err != nil {
		logger.Error("[jukebox] List available device configs failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrJbxListDevicesFailed)
		return
	}
	if list == nil {
		list = []*domain.AudioDeviceConfig{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"devices": list})
}

func (h *JukeboxHandler) CreateDeviceConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string            `json:"name"`
		DeviceType string            `json:"device_type"` // local, mpd, airplay
		DeviceID   string            `json:"device_id"`
		Driver     string            `json:"driver"`
		Config     map[string]string `json:"config"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	if req.Name == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrLibNameRequired)
		return
	}
	if req.DeviceID == "" {
		writeCodedError(w, http.StatusBadRequest, domain.ErrJbxDeviceIDRequired)
		return
	}
	if req.DeviceType == "" {
		req.DeviceType = "local"
	}
	if req.Driver == "" {
		req.Driver = "pulseaudio"
	}

	d := &domain.AudioDeviceConfig{
		ID:         domain.NewID(),
		Name:       req.Name,
		DeviceType: req.DeviceType,
		DeviceID:   req.DeviceID,
		Driver:     req.Driver,
		Config:     req.Config,
	}
	if d.Config == nil {
		d.Config = make(map[string]string)
	}

	if err := h.audioDeviceRepo.Create(r.Context(), d); err != nil {
		logger.Error("[jukebox] Create device config failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (h *JukeboxHandler) UpdateDeviceConfig(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	d, err := h.audioDeviceRepo.GetByID(r.Context(), id)
	if err != nil {
		writeCodedError(w, http.StatusNotFound, domain.ErrJbxDeviceNotFound)
		return
	}

	var req struct {
		Name       *string           `json:"name"`
		DeviceType *string           `json:"device_type"`
		DeviceID   *string           `json:"device_id"`
		Driver     *string           `json:"driver"`
		Config     map[string]string `json:"config"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeCodedError(w, http.StatusBadRequest, domain.ErrInvalidBody)
		return
	}
	if req.Name != nil {
		d.Name = *req.Name
	}
	if req.DeviceType != nil {
		d.DeviceType = *req.DeviceType
	}
	if req.DeviceID != nil {
		d.DeviceID = *req.DeviceID
	}
	if req.Driver != nil {
		d.Driver = *req.Driver
	}
	if req.Config != nil {
		d.Config = req.Config
	}

	if err := h.audioDeviceRepo.Update(r.Context(), d); err != nil {
		logger.Error("[jukebox] Update device config failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *JukeboxHandler) DeleteDeviceConfig(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	boundJbx, err := h.audioDeviceRepo.GetBoundJukebox(r.Context(), id)
	if err == nil && boundJbx != "" {
		var jbxName string
		// try to get name
		if jbx, err := h.jukeboxRepo.GetByID(r.Context(), boundJbx); err == nil {
			jbxName = jbx.Name
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   domain.ErrJbxDeviceIsBound.DefaultMessage(),
			"code":    domain.ErrJbxDeviceIsBound,
			"jukebox": jbxName,
		})
		return
	}
	if err := h.audioDeviceRepo.Delete(r.Context(), id); err != nil {
		logger.Error("[jukebox] Delete device config failed: %v", err)
		writeCodedError(w, http.StatusInternalServerError, domain.ErrInternal)
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}
