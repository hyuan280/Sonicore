package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/mux"

	"github.com/sonicore/server/internal/api/middleware"
	"github.com/sonicore/server/internal/api/rest"
	"github.com/sonicore/server/internal/api/subsonic"
	"github.com/sonicore/server/internal/api/ws"
	"github.com/sonicore/server/internal/config"
	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/core/port"
	"github.com/sonicore/server/internal/core/service"
	"github.com/sonicore/server/internal/infrastructure/auth"
	"github.com/sonicore/server/internal/infrastructure/cache"
	"github.com/sonicore/server/internal/infrastructure/download"
	"github.com/sonicore/server/internal/infrastructure/external/netease"
	"github.com/sonicore/server/internal/infrastructure/logger"
	"github.com/sonicore/server/internal/infrastructure/lyrics"
	"github.com/sonicore/server/internal/infrastructure/metadata"
	"github.com/sonicore/server/internal/infrastructure/player"
	"github.com/sonicore/server/internal/infrastructure/repository"
	"github.com/sonicore/server/internal/infrastructure/secrets"
	"github.com/sonicore/server/internal/infrastructure/task"
	"github.com/sonicore/server/internal/infrastructure/transcoder"
	pluginmgr "github.com/sonicore/server/internal/plugin"
)

func writeCodedError(w http.ResponseWriter, status int, code domain.ErrorCode) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error": code.DefaultMessage(),
		"code":  int(code),
	})
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

type Server struct {
	cfg     *config.Config
	db      *sql.DB
	vk      *cache.Valkey
	sched   *task.Scheduler
	router  *mux.Router
	http    *http.Server
	plugins *pluginmgr.Manager
}

func systemWarnings(ctx context.Context, db *sql.DB, cfg *config.Config) ([]config.SystemWarning, error) {
	warnings := cfg.CheckStorageDirs(ctx)
	addWarning := func(path string, err error) {
		if err != nil {
			warnings = append(warnings, config.SystemWarning{Severity: config.SeverityWarning, Path: path, Message: err.Error()})
		}
	}
	checkOptionalDir := func(dir string) {
		if ctx.Err() == nil {
			addWarning(dir, config.InitWritableDir(dir))
		}
	}
	if cfg.Log.FileOutput {
		path := cfg.Log.OutputPath(cfg.Data.DataDir)
		checkOptionalDir(filepath.Dir(path))
		if ctx.Err() == nil {
			addWarning(path, checkLogAppend(path))
		}
	}
	pluginsDir := filepath.Join(cfg.Data.DataDir, "plugins")
	if ctx.Err() == nil {
		if err := config.CheckReadableDir(pluginsDir); err != nil {
			addWarning(pluginsDir, err)
		} else if ctx.Err() == nil {
			addWarning(pluginsDir, config.CheckWritableDir(pluginsDir))
		}
	}
	checkOptionalDir(logger.PluginLogDir(cfg.Data.DataDir))
	if err := ctx.Err(); err != nil {
		return warnings, err
	}
	libraries, err := repository.NewLibraryRepo(db).FindAll(ctx)
	if err != nil {
		return warnings, fmt.Errorf("could not check library storage: %w", err)
	}
	for _, lib := range libraries {
		for _, root := range []string{cfg.Data.ImagesDir, cfg.Data.LyricsDir} {
			if err := ctx.Err(); err != nil {
				return warnings, err
			}
			dir := filepath.Join(root, lib.ID)
			// Missing directories are created by the first write. The roots
			// have already been checked, so only probe existing directories.
			if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err := config.CheckWritableDir(dir); err != nil {
				warnings = append(warnings, config.SystemWarning{Severity: config.SeverityError, Path: dir, LibraryID: lib.ID, Message: err.Error()})
			}
		}
	}
	installed, err := pluginmgr.NewRepo(db).List(ctx)
	if err != nil {
		return warnings, fmt.Errorf("could not check plugin logs: %w", err)
	}
	for _, plugin := range installed {
		if err := ctx.Err(); err != nil {
			return warnings, err
		}
		if path := logger.PluginLogPath(cfg.Data.DataDir, plugin.ID); path != "" {
			addWarning(path, checkLogAppend(path))
		}
	}
	return warnings, nil
}

func checkLogAppend(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, linkErr := os.Lstat(path); errors.Is(linkErr, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("log target %q is not a regular file", path)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	return file.Close()
}

func newSystemWarningsHandler(initial []config.SystemWarning, check func(context.Context) ([]config.SystemWarning, error)) http.HandlerFunc {
	return systemWarningsHandlerWithTimeout(initial, check, 10*time.Second)
}

func systemWarningsHandlerWithTimeout(initial []config.SystemWarning, check func(context.Context) ([]config.SystemWarning, error), timeout time.Duration) http.HandlerFunc {
	var warningSnapshot atomic.Pointer[[]config.SystemWarning]
	storeWarnings := func(warnings []config.SystemWarning) {
		if warnings == nil {
			warnings = []config.SystemWarning{}
		}
		warningSnapshot.Store(&warnings)
	}
	storeWarnings(initial)
	var checkingWarnings atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost {
			if !checkingWarnings.CompareAndSwap(false, true) {
				writeCodedError(w, http.StatusConflict, domain.ErrAdminSystemCheckBusy)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			done := make(chan error, 1)
			// Keep the slot until the actual filesystem work exits. A hung
			// mount may strand one worker, but cannot accumulate requests.
			go func() {
				var err error
				defer func() { done <- err }()
				defer checkingWarnings.Store(false)
				var warnings []config.SystemWarning
				warnings, err = check(ctx)
				if err == nil && ctx.Err() == nil {
					storeWarnings(warnings)
				}
			}()
			select {
			case <-ctx.Done():
				if r.Context().Err() == nil {
					writeCodedError(w, http.StatusGatewayTimeout, domain.ErrAdminSystemCheckTimeout)
				}
				return
			case err := <-done:
				if ctx.Err() != nil {
					if r.Context().Err() == nil {
						writeCodedError(w, http.StatusGatewayTimeout, domain.ErrAdminSystemCheckTimeout)
					}
					return
				}
				if err != nil {
					logger.Warn("[storage] %v", err)
					writeCodedError(w, http.StatusServiceUnavailable, domain.ErrAdminSystemCheckFailed)
					return
				}
			}
		}
		writeJSON(w, http.StatusOK, *warningSnapshot.Load())
	}
}

func New(cfg *config.Config) (*Server, error) {
	resolved := *cfg
	resolved.Data = cfg.Data.WithStorageDefaults()
	cfg = &resolved
	db, err := repository.NewDB(cfg.Database)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}

	if err := repository.RunMigrations(db); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	pluginsDir := filepath.Join(cfg.Data.DataDir, "plugins")
	pluginRepo := pluginmgr.NewRepo(db)
	// Only provision a missing directory on a fresh installation. Creating
	// an empty replacement for a missing mount could erase installed records.
	if _, err := os.Lstat(pluginsDir); errors.Is(err, os.ErrNotExist) {
		if installed, err := pluginRepo.List(context.Background()); err == nil && len(installed) == 0 {
			if err := os.MkdirAll(pluginsDir, 0755); err != nil {
				logger.Warn("[plugin] create installation directory: %v", err)
			}
		}
	}
	warnings, err := systemWarnings(context.Background(), db, cfg)
	if err != nil {
		warnings = append(warnings, config.SystemWarning{Severity: config.SeverityWarning, Message: err.Error()})
	}
	warningsHandler := newSystemWarningsHandler(warnings, func(ctx context.Context) ([]config.SystemWarning, error) {
		return systemWarnings(ctx, db, cfg)
	})
	for _, warning := range warnings {
		switch warning.Severity {
		case config.SeverityError:
			logger.Error("[storage] %s", warning.Message)
		case config.SeverityWarning:
			logger.Warn("[storage] %s", warning.Message)
		default:
			logger.Info("[storage] %s", warning.Message)
		}
	}

	if err := transcoder.Init(cfg.Data.CacheDir); err != nil {
		logger.Error("[transcoder] init: %v", err)
	}

	vk := cache.NewValkey(cfg.Redis)
	if err := vk.Ping(context.Background()); err != nil {
		return nil, fmt.Errorf("valkey ping failed: %w", err)
	}
	logger.Info("[cache] connected to Valkey")

	jwtService := auth.NewJWTService(cfg.JWT.Secret, cfg.JWT.Expiration)
	tokenStore := cache.NewTokenStore(vk)
	sessionStore := cache.NewSessionStore(vk)
	playMarkers := cache.NewPlayMarkerStore(vk)

	refreshExp, err := time.ParseDuration(cfg.JWT.RefreshExpiration)
	if err != nil {
		refreshExp = 720 * time.Hour
	}

	engineManager := player.NewEngineManager()

	pulseServer := cfg.Audio.PulseServer
	if pulseServer == "" {
		pulseServer = os.Getenv("SONICORE_AUDIO_PULSE_SERVER")
	}
	if pulseServer != "" {
		os.Setenv("PULSE_SERVER", pulseServer)
		logger.Info("[audio] pulse server: %s", pulseServer)
	}

	mbCfg := metadata.MBConfig{
		Enabled:   cfg.Metadata.MusicBrainzEnabled,
		APIURL:    cfg.Metadata.MusicBrainzAPIURL,
		RateLimit: cfg.Metadata.MusicBrainzRateLimit,
		AppName:   cfg.Metadata.MusicBrainzAppName,
		AppVer:    cfg.Metadata.MusicBrainzAppVersion,
	}
	// One shared MusicBrainz client for every request path (cover restore,
	// scans, manual identify): a single rate limiter and HTTP client instead
	// of a fresh instance per registry build. Runtime settings propagate via
	// ApplyConfig (MBConfig.Client).
	mbClient := metadata.NewMBClient(mbCfg)
	platformProviders, neteaseProvider := buildPlatformProviders(cfg)
	// Runtime settings (netEase cookie, metadata switches) are read through a
	// short-TTL cache so the per-request / per-cover lookups do not hit the
	// database on every outbound API call; admin changes still apply within
	// the TTL window.
	settingsRepo := repository.NewSettingsRepo(db)
	cachedSettings := newCachedSettings()
	// At-rest encryption for platform credentials stored in the settings DB,
	// keyed off the master (JWT) secret via HKDF. A weak (short) secret is a
	// startup error, not a panic: the caller surfaces an actionable message
	// and the process exits cleanly.
	enc, err := secrets.New([]byte(cfg.JWT.Secret))
	if err != nil {
		return nil, err
	}
	// Wire the runtime NetEase cookie (admin settings) into the shared
	// provider so changes apply without a restart. The stored value is
	// encrypted at rest; decrypt it at the point of use.
	neteaseProvider.SetCookieProvider(func() string {
		raw := cachedSettings.get(settingsRepo, repository.CategorySource, "netease.cookie")
		if raw == "" {
			return ""
		}
		dec, err := enc.Decrypt(raw)
		if err != nil {
			logger.Info("[server] decrypt netease cookie: %v", err)
			return ""
		}
		return dec
	})
	// The NetEase request pacing follows the runtime admin setting
	// (source.netease.rate_limit), falling back to the config value; an
	// empty/invalid setting keeps the config default.
	neteaseProvider.SetRateLimitProvider(func() int {
		raw := cachedSettings.get(settingsRepo, repository.CategorySource, "netease.rate_limit")
		if n, err := strconv.Atoi(raw); err == nil {
			return n
		}
		return cfg.Platforms.Netease.RateLimit
	})
	// Runtime log level override from admin settings.
	if lvl := cachedSettings.get(settingsRepo, repository.CategorySystem, "log.level"); lvl != "" {
		if _, ok := logger.ParseLevelOk(lvl); !ok {
			logger.Warn("[server] invalid log_level %q in settings, ignoring", lvl)
		} else {
			logger.SetLevel(lvl)
		}
	}
	// One cover manager shared by the scanner and the HTTP cover handlers so
	// extraction is serialized across both paths. Its platform lookup builds
	// the registry from the same switches the scanner uses.
	umRepo := repository.NewUserMetadataRepo(db)
	buildRegistry := func() *metadata.Registry {
		mbCfg := mbCfg
		mbCfg.Client = mbClient
		// Read every runtime switch in one batched, TTL-cached query so a cold
		// cache (or a failing DB) does not serialize one timeout per key on
		// the cover hot path.
		vals := cachedSettings.getMany(settingsRepo, repository.CategorySource,
			"musicbrainz.enabled", "musicbrainz.api_url",
			"musicbrainz.rate_limit", "netease.enabled")
		if enabled := vals["musicbrainz.enabled"]; enabled != "" {
			mbCfg.Enabled = enabled == "true"
		}
		if url := vals["musicbrainz.api_url"]; url != "" {
			mbCfg.APIURL = url
		}
		if rl := vals["musicbrainz.rate_limit"]; rl != "" {
			if n, err := strconv.Atoi(rl); err != nil || n <= 0 {
				logger.Warn("[server] invalid musicbrainz rate limit %q", rl)
			} else {
				mbCfg.RateLimit = n
			}
		}
		neEnabled := cfg.Metadata.NeteaseEnabled
		if enabled := vals["netease.enabled"]; enabled != "" {
			neEnabled = enabled == "true"
		}
		var sources []port.MetadataSource
		sources = append(sources, metadata.NewMBSource(mbCfg))
		if neEnabled && neteaseProvider != nil {
			sources = append(sources, metadata.NewNeteaseSource(neteaseProvider, true))
		}
		sources = append(sources, metadata.NewUserSource(umRepo))
		return metadata.BuildRegistry(sources...)
	}
	covers := metadata.NewCoverManager(cfg.Data.ImagesDir, db, buildRegistry)

	notifService := service.NewNotificationService(cfg.Notification, repository.NewUserRepo(db), repository.NewSettingsRepo(db), enc, repository.NewNotificationPrefRepo(db))

	// Central task system: components register their periodic work here and
	// the scheduler owns timing, execution and status reporting. The auth
	// rate limiter is created up here (instead of inside registerRoutes) so
	// its cleanup pass can be registered as a task. Plugin-declared
	// schedules are registered into the same scheduler by the plugin
	// manager, so it must exist before plugin discovery starts.
	sched := task.NewScheduler(task.NewTaskStateStore(repository.NewTaskStateRepo(db)))
	authLimiter := middleware.NewRateLimiter(10, time.Minute)
	if err := sched.Register(task.Spec{
		ID: "cover_cleanup", Source: "system", Provider: "metadata",
		Name: "Cover cache cleanup", Interval: 5 * time.Minute,
	}, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return errors.Join(rest.SweepCoverPreviewFiles(cfg.Data.CacheDir), covers.SweepObsoleteCoverFiles(ctx), covers.SweepCoverStagingFiles(ctx))
	}); err != nil {
		return nil, fmt.Errorf("register task cover_cleanup: %w", err)
	}
	if err := sched.Register(task.Spec{
		ID:       "transcode_cache_cleanup",
		Source:   "system",
		Provider: "transcoder",
		Name:     "Transcode cache cleanup",
		Interval: 24 * time.Hour,
	}, func(ctx context.Context) error {
		return transcoder.CleanCacheOnce()
	}); err != nil {
		return nil, fmt.Errorf("register task transcode_cache_cleanup: %w", err)
	}
	if err := sched.Register(task.Spec{
		ID:       "auth_ratelimit_cleanup",
		Source:   "system",
		Provider: "middleware",
		Name:     "Login rate limiter cleanup",
		Interval: 10 * time.Minute,
	}, func(ctx context.Context) error {
		authLimiter.CleanupOnce()
		return nil
	}); err != nil {
		return nil, fmt.Errorf("register task auth_ratelimit_cleanup: %w", err)
	}

	// Plugin system: discover plugins under {data_dir}/plugins, launch the
	// enabled ones and register their notifier adapters. A single plugin
	// failing to start never aborts server startup (it is marked errored).
	// Plugin channels are wired through the generic notification channel
	// control, so the notification subsystem cannot tell plugins apart from
	// built-in channels.
	pluginManager := pluginmgr.NewManager(
		pluginsDir,
		pluginRepo,
		notifService.RegisterNotifier,
		notifService.RegisterChannelController,
		notifService.UnregisterNotifier,
		sched,
	)
	startPlugins := func(ctx context.Context) error {
		return pluginManager.StartExisting(ctx)
	}
	pluginStartErr := startPlugins(context.Background())
	if pluginStartErr != nil {
		logger.Warn("[plugin] plugin manager start: %v", pluginStartErr)
	}

	// Marketplace: built-in official repos are seeded from
	// plugin.OfficialRepos (never overwriting admin edits); a scheduled
	// task syncs every configured repo and flags installed plugins with a
	// newer upstream version. The first sync runs once at startup so the
	// market tab is populated without waiting for the interval.
	marketSvc := pluginmgr.NewMarket(pluginsDir, filepath.Join(cfg.Data.CacheDir, "plugins"), pluginRepo, pluginManager)
	// Wire the runtime GitHub token (admin settings) into the marketplace so
	// download-count lookups can use an authenticated GitHub API (higher rate
	// limit). The stored value is encrypted at rest; decrypt at the point of use.
	marketSvc.SetGitHubTokenProvider(func() string {
		raw := cachedSettings.get(settingsRepo, repository.CategorySystem, "plugins.github_token")
		if raw == "" {
			return ""
		}
		dec, err := enc.Decrypt(raw)
		if err != nil {
			logger.Info("[server] decrypt github token: %v", err)
			return ""
		}
		return dec
	})
	// Wire the runtime GitHub proxy (admin network settings) into the
	// marketplace. When "use global proxy" is enabled AND a global proxy is
	// actually configured, GitHub uses the global proxy URL; otherwise it uses
	// the dedicated GitHub proxy URL (so enabling the switch with an empty
	// global proxy never silently drops the configured GitHub proxy). An empty
	// result means no proxy (direct connection).
	marketSvc.SetGitHubProxyProvider(func() string {
		if cachedSettings.get(settingsRepo, repository.CategoryNetwork, "github.use_global") == "true" {
			if global := cachedSettings.get(settingsRepo, repository.CategoryNetwork, "proxy_url"); global != "" {
				return global
			}
		}
		return cachedSettings.get(settingsRepo, repository.CategoryNetwork, "github.proxy_url")
	})
	if err := marketSvc.SeedOfficialRepos(context.Background()); err != nil {
		logger.Warn("[plugin-market] seed official repos: %v", err)
	}
	var reconciliationMu sync.Mutex
	reconciled := false
	syncAndReconcile := func(ctx context.Context) error {
		syncErr := marketSvc.Sync(ctx)
		reconciliationMu.Lock()
		defer reconciliationMu.Unlock()
		if reconciled {
			return syncErr
		}
		if pluginStartErr != nil {
			pluginStartErr = startPlugins(ctx)
			if pluginStartErr != nil {
				return errors.Join(syncErr, pluginStartErr)
			}
		}
		err := marketSvc.Reconcile(ctx)
		reconciled = err == nil
		return errors.Join(syncErr, err)
	}
	if err := sched.Register(task.Spec{
		ID:       "plugin_repo_sync",
		Source:   "system",
		Provider: "plugin",
		Name:     "Plugin repository sync",
		Interval: 6 * time.Hour,
	}, syncAndReconcile); err != nil {
		return nil, fmt.Errorf("register task plugin_repo_sync: %w", err)
	}
	go func() {
		if err := syncAndReconcile(context.Background()); err != nil {
			logger.Warn("[plugin-market] initial sync and reconciliation: %v", err)
		}
	}()

	scannerService := service.NewScannerService(db, cfg.Data.ImagesDir, cfg.Data.LyricsDir, mbCfg, mbClient, neteaseProvider, cfg.Metadata.NeteaseEnabled, covers, notifService)
	downloadManager := download.NewManager(db)
	wsHub := ws.NewHub()

	router := mux.NewRouter()
	middleware.SetTrustedProxies(cfg.Server.TrustedProxies)
	registerRoutes(router, db, jwtService, tokenStore, sessionStore, playMarkers, scannerService, notifService, downloadManager, engineManager, wsHub, refreshExp, cfg, platformProviders, neteaseProvider, covers, enc, mbClient, sched, authLimiter, pluginManager, marketSvc, warningsHandler)

	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	httpSrv := &http.Server{
		Addr:         addr,
		Handler:      corsMiddleware(router),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	return &Server{
		cfg:     cfg,
		db:      db,
		vk:      vk,
		sched:   sched,
		router:  router,
		http:    httpSrv,
		plugins: pluginManager,
	}, nil
}

func registerRoutes(r *mux.Router, db *sql.DB, jwtService *auth.JWTService, tokenStore *cache.TokenStore, sessionStore *cache.SessionStore, playMarkers *cache.PlayMarkerStore, scannerService *service.ScannerService, notifService *service.NotificationService, downloadManager *download.Manager, engineManager *player.EngineManager, wsHub *ws.Hub, refreshExp time.Duration, cfg *config.Config, platformProviders map[string]port.PlatformProvider, neteaseProvider *netease.Provider, covers *metadata.CoverManager, enc *secrets.Encryptor, mbClient *metadata.MBClient, taskSched *task.Scheduler, authLimiter *middleware.RateLimiter, pluginManager *pluginmgr.Manager, marketSvc *pluginmgr.Market, warningsHandler http.HandlerFunc) {
	r.Use(loggingMiddleware)

	r.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("pong"))
	}).Methods("GET")

	subsonicHandler := subsonic.NewHandler(db, jwtService, scannerService, engineManager, playMarkers)
	r.PathPrefix("/rest").Handler(subsonicHandler)

	api := r.PathPrefix("/api").Subrouter()

	healthHandler := rest.NewHealthHandler(db)
	api.Handle("/health", healthHandler).Methods("GET")

	// Public: check registration status
	api.HandleFunc("/auth/registration-status", func(w http.ResponseWriter, r *http.Request) {
		settingsRepo := repository.NewSettingsRepo(db)
		allowReg, _ := settingsRepo.Get(r.Context(), repository.CategorySystem, "allow_registration")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"allow_registration": allowReg == "true",
		})
	}).Methods("GET")

	authRateLimit := middleware.RateLimitMiddleware(authLimiter)

	authHandler := rest.NewAuthHandler(db, jwtService, tokenStore, sessionStore, refreshExp)
	authR := api.PathPrefix("/auth").Subrouter()
	authR.Use(authRateLimit)
	authR.HandleFunc("/register", authHandler.Register).Methods("POST")
	authR.HandleFunc("/login", authHandler.Login).Methods("POST")
	authR.HandleFunc("/refresh", authHandler.Refresh).Methods("POST")
	authR.HandleFunc("/logout", authHandler.Logout).Methods("POST")

	protected := r.PathPrefix("/api").Subrouter()
	authenticate := middleware.AuthMiddleware(jwtService, repository.NewUserRepo(db).AuthState)
	protected.Use(authenticate)

	libHandler := rest.NewLibraryHandler(db, cfg.Data.ImagesDir, cfg.Data.LyricsDir, covers, engineManager, scannerService)
	protected.HandleFunc("/libraries", libHandler.Create).Methods("POST")
	protected.HandleFunc("/libraries", libHandler.List).Methods("GET")
	protected.HandleFunc("/libraries/{id}", libHandler.Get).Methods("GET")
	protected.HandleFunc("/libraries/{id}", libHandler.Delete).Methods("DELETE")
	protected.HandleFunc("/libraries/{id}/members", libHandler.ListMembers).Methods("GET")
	protected.HandleFunc("/libraries/{id}/members", libHandler.AddMember).Methods("POST")
	protected.HandleFunc("/libraries/{id}/members/{userId}", libHandler.RemoveMember).Methods("DELETE")
	protected.HandleFunc("/libraries/{id}/members/{userId}", libHandler.UpdateMemberRole).Methods("PUT")

	scanHandler := rest.NewScanHandler(db, scannerService)
	protected.HandleFunc("/libraries/{id}/scan", scanHandler.Start).Methods("POST")
	protected.HandleFunc("/libraries/{id}/scan/status", scanHandler.Status).Methods("GET")

	metadataHandler := rest.NewMetadataHandler(db, metadata.MBConfig{
		Enabled:   cfg.Metadata.MusicBrainzEnabled,
		APIURL:    cfg.Metadata.MusicBrainzAPIURL,
		RateLimit: cfg.Metadata.MusicBrainzRateLimit,
		AppName:   cfg.Metadata.MusicBrainzAppName,
		AppVer:    cfg.Metadata.MusicBrainzAppVersion,
	}, mbClient, neteaseProvider, cfg.Metadata.NeteaseEnabled, covers)
	metadataHandler.LibraryEdits = scannerService
	protected.HandleFunc("/metadata/identify", middleware.RequireTrackMetadataPermission(metadataHandler.Identify)).Methods("POST")
	protected.HandleFunc("/metadata/reidentify", middleware.RequireTrackMetadataPermission(metadataHandler.Reidentify)).Methods("POST")
	protected.HandleFunc("/metadata/search/track", metadataHandler.SearchTrack).Methods("POST")
	protected.HandleFunc("/metadata/save", middleware.RequireTrackMetadataPermission(metadataHandler.Save)).Methods("POST")
	protected.HandleFunc("/metadata/search/artist", metadataHandler.SearchArtist).Methods("POST")
	protected.HandleFunc("/metadata/search/album", metadataHandler.SearchRelease).Methods("POST")
	protected.HandleFunc("/metadata/sources", metadataHandler.ListSources).Methods("GET")

	userHandler := rest.NewUserHandler(db, sessionStore, tokenStore)
	protected.HandleFunc("/user/me", userHandler.Me).Methods("GET")
	protected.HandleFunc("/user/me", userHandler.MeRenew).Methods("POST")
	protected.HandleFunc("/user/password", userHandler.ChangePassword).Methods("PUT")
	protected.HandleFunc("/user/avatar", userHandler.GetAvatar).Methods("GET")
	protected.HandleFunc("/user/avatar", userHandler.UploadAvatar).Methods("PUT")

	browseHandler := rest.NewDataHandler(db)
	protected.HandleFunc("/data/tracks", browseHandler.Tracks).Methods("GET")
	protected.HandleFunc("/data/tracks/byids", browseHandler.TracksByIDs).Methods("POST")
	protected.HandleFunc("/data/search", browseHandler.Search).Methods("GET")
	protected.HandleFunc("/data/artists", browseHandler.Artists).Methods("GET")
	protected.HandleFunc("/data/artists/{artistId}", browseHandler.ArtistDetail).Methods("GET")
	protected.HandleFunc("/data/artists/{artistId}/queue", browseHandler.ArtistQueue).Methods("GET")
	protected.HandleFunc("/data/albums", browseHandler.Albums).Methods("GET")
	protected.HandleFunc("/data/albums/{albumId}", browseHandler.AlbumDetail).Methods("GET")

	lyricsStore := lyrics.NewStore(cfg.Data.LyricsDir)
	lyricsHandler := rest.NewLyricsHandler(db, lyricsStore)
	lyricsHandler.LibraryEdits = scannerService
	protected.HandleFunc("/data/tracks/lyrics", lyricsHandler.GetLyrics).Methods("GET")
	protected.HandleFunc("/data/tracks/lyrics", lyricsHandler.UpdateLyrics).Methods("POST")
	protected.HandleFunc("/data/tracks/lyrics/slots", lyricsHandler.GetSlots).Methods("GET")
	protected.HandleFunc("/data/tracks/lyrics/user", lyricsHandler.SaveUserLyrics).Methods("PUT")

	streamHandler := rest.NewStreamHandler(db, sessionStore)
	api.HandleFunc("/s/{session}/{id}", streamHandler.ServeStream).Methods("GET")
	api.HandleFunc("/s/{session}/{id}/transcode-status", streamHandler.ServeTranscodeStatus).Methods("GET")

	coverHandler := rest.NewCoverHandler(db, cfg.Data.ImagesDir, cfg.Data.CacheDir, sessionStore, covers)
	coverHandler.LibraryEdits = scannerService
	api.HandleFunc("/c/{session}/{imageId}", coverHandler.Serve).Methods("GET")
	protected.HandleFunc("/data/tracks/{trackId}/cover", coverHandler.EditState).Methods("GET")
	protected.HandleFunc("/data/tracks/{trackId}/cover", coverHandler.SaveCover).Methods("PUT")
	protected.HandleFunc("/data/tracks/{trackId}/cover/current", coverHandler.EditCurrent).Methods("GET")
	protected.HandleFunc("/data/tracks/{trackId}/cover/previews", coverHandler.CreatePreview).Methods("POST")
	protected.HandleFunc("/data/tracks/{trackId}/cover/previews/{previewId}", coverHandler.GetPreview).Methods("GET")
	protected.HandleFunc("/data/tracks/{trackId}/cover/previews/{previewId}", coverHandler.DiscardPreview).Methods("DELETE")

	userData := rest.NewUserDataHandler(db, playMarkers)
	protected.HandleFunc("/user/favorites/list", userData.ListFavorites).Methods("GET")
	protected.HandleFunc("/user/favorites/add", userData.AddFavorites).Methods("POST")
	protected.HandleFunc("/user/favorites/check", userData.CheckFavorites).Methods("POST")
	protected.HandleFunc("/user/favorites/remove", userData.RemoveFavorites).Methods("POST")
	protected.HandleFunc("/user/history/list", userData.ListHistory).Methods("GET")
	protected.HandleFunc("/user/history/add", userData.AddHistory).Methods("POST")
	protected.HandleFunc("/user/history/remove", userData.RemoveHistoryItems).Methods("POST")
	protected.HandleFunc("/user/playlists", userData.ListPlaylists).Methods("GET")
	protected.HandleFunc("/user/playlists", userData.CreatePlaylist).Methods("POST")
	protected.HandleFunc("/user/playlists/{id}", userData.GetPlaylist).Methods("GET")
	protected.HandleFunc("/user/playlists/{id}", userData.DeletePlaylist).Methods("DELETE")
	protected.HandleFunc("/user/playlists/{id}/tracks/add", userData.AddTracksToPlaylist).Methods("POST")
	protected.HandleFunc("/user/playlists/{id}/tracks/remove", userData.RemoveTracksFromPlaylist).Methods("POST")
	protected.HandleFunc("/user/settings", userData.GetSettings).Methods("GET")
	protected.HandleFunc("/user/settings", userData.UpdateSettings).Methods("PUT")
	protected.HandleFunc("/user/queue", userData.GetQueue).Methods("GET")
	protected.HandleFunc("/user/queue", userData.SaveQueue).Methods("PUT")

	downloadHandler := rest.NewDownloadHandler(db, downloadManager)
	protected.HandleFunc("/libraries/{id}/downloads", downloadHandler.Create).Methods("POST")
	protected.HandleFunc("/libraries/{id}/downloads", downloadHandler.List).Methods("GET")
	protected.HandleFunc("/libraries/{id}/downloads/{jobId}", downloadHandler.Get).Methods("GET")
	protected.HandleFunc("/libraries/{id}/downloads/{jobId}", downloadHandler.Cancel).Methods("DELETE")

	// External music platforms (charts, search, details). /plat/list is
	// always registered so the frontend can distinguish "no platform
	// enabled" from a broken proxy.
	platformHandler := rest.NewPlatformHandler(platformProviders)
	protected.HandleFunc("/plat/list", platformHandler.List).Methods("GET")
	if len(platformProviders) > 0 {
		protected.HandleFunc("/plat/{name}/charts", platformHandler.ListCharts).Methods("GET")
		protected.HandleFunc("/plat/{name}/charts/{id}", platformHandler.GetChart).Methods("GET")
		protected.HandleFunc("/plat/{name}/search", platformHandler.Search).Methods("GET")
		protected.HandleFunc("/plat/{name}/tracks/{id}", platformHandler.GetTrack).Methods("GET")
		protected.HandleFunc("/plat/{name}/artists/{id}", platformHandler.GetArtist).Methods("GET")
		protected.HandleFunc("/plat/{name}/artists/{id}/tracks", platformHandler.GetArtistTracks).Methods("GET")
	}

	// Jukebox
	jukeboxHandler := rest.NewJukeboxHandler(db, engineManager, wsHub)
	jukebox := r.PathPrefix("/api/jukeboxes").Subrouter()
	jukebox.Use(authenticate)
	jukebox.HandleFunc("", jukeboxHandler.List).Methods("GET")
	jukebox.HandleFunc("", jukeboxHandler.Create).Methods("POST")
	jukebox.HandleFunc("/{id}", jukeboxHandler.Get).Methods("GET")
	jukebox.HandleFunc("/{id}", jukeboxHandler.Update).Methods("PUT")
	jukebox.HandleFunc("/{id}", jukeboxHandler.Delete).Methods("DELETE")
	jukebox.HandleFunc("/{id}/status", jukeboxHandler.Status).Methods("GET")
	jukebox.HandleFunc("/{id}/play/{trackId}", jukeboxHandler.Play).Methods("POST")
	jukebox.HandleFunc("/{id}/stop", jukeboxHandler.Stop).Methods("POST")
	jukebox.HandleFunc("/{id}/prev", jukeboxHandler.Prev).Methods("POST")
	jukebox.HandleFunc("/{id}/next", jukeboxHandler.Next).Methods("POST")
	jukebox.HandleFunc("/{id}/volume", jukeboxHandler.Volume).Methods("PUT")
	jukebox.HandleFunc("/{id}/mode", jukeboxHandler.PlayMode).Methods("PUT")
	jukebox.HandleFunc("/{id}/queue", jukeboxHandler.Queue).Methods("GET", "POST", "DELETE")
	jukebox.HandleFunc("/{id}/queue/{index}", jukeboxHandler.RemoveFromQueue).Methods("DELETE")
	jukebox.HandleFunc("/{id}/shuffle", jukeboxHandler.Shuffle).Methods("POST")
	jukebox.HandleFunc("/{id}/queue/set", jukeboxHandler.SetQueue).Methods("PUT")
	jukebox.HandleFunc("/{id}/settings", jukeboxHandler.UpdateSettings).Methods("PUT")

	protected.HandleFunc("/audio/devices", jukeboxHandler.AudioDevices).Methods("GET")
	audioCfg := api.PathPrefix("/audio/device/configs").Subrouter()
	audioCfg.Use(authenticate)
	audioCfg.HandleFunc("", jukeboxHandler.ListDeviceConfigs).Methods("GET")
	audioCfg.HandleFunc("", jukeboxHandler.CreateDeviceConfig).Methods("POST")
	audioCfg.HandleFunc("/available", jukeboxHandler.ListAvailableDeviceConfigs).Methods("GET")
	audioCfg.HandleFunc("/{id}", jukeboxHandler.UpdateDeviceConfig).Methods("PUT")
	audioCfg.HandleFunc("/{id}", jukeboxHandler.DeleteDeviceConfig).Methods("DELETE")

	// WebSocket
	r.HandleFunc("/ws/{session}", func(w http.ResponseWriter, r *http.Request) {
		sessionToken := mux.Vars(r)["session"]
		if sessionToken == "" {
			writeCodedError(w, http.StatusUnauthorized, domain.ErrStreamMissingSession)
			return
		}
		if _, err := sessionStore.Validate(r.Context(), sessionToken); err != nil {
			writeCodedError(w, http.StatusUnauthorized, domain.ErrStreamInvalidSession)
			return
		}
		wsHub.Handle(w, r)
	})

	// Admin
	adminHandler := rest.NewAdminHandler(db, enc, func(ctx context.Context) { notifService.ReloadEmailConfig(ctx) })
	admin := r.PathPrefix("/api/admin").Subrouter()
	admin.Use(authenticate)
	admin.Use(rest.AdminOnly)
	admin.HandleFunc("/system/warnings", warningsHandler).Methods("GET", "POST")
	admin.HandleFunc("/users", adminHandler.ListUsers).Methods("GET")
	admin.HandleFunc("/users/{id}/role", adminHandler.UpdateUserRole).Methods("PUT")
	admin.HandleFunc("/users/{id}/avatar", adminHandler.GetUserAvatar).Methods("GET")
	admin.HandleFunc("/settings/{category}", adminHandler.GetSettings).Methods("GET")
	admin.HandleFunc("/settings/{category}", adminHandler.UpdateSettings).Methods("PUT")
	admin.HandleFunc("/settings/source/netease/test", rest.NewNeteaseCookieTestHandler(neteaseProvider.TestSearchCookie)).Methods("POST")
	admin.HandleFunc("/dirs", adminHandler.ListDirs).Methods("GET")

	// Notification channels
	notifHandler := rest.NewNotificationHandler(notifService)
	notif := r.PathPrefix("/api/notifications").Subrouter()
	notif.Use(authenticate)
	notif.Use(rest.AdminOnly)
	notif.HandleFunc("/channels", notifHandler.ListChannels).Methods("GET")
	notif.HandleFunc("/channels/{type}/enabled", notifHandler.SetChannelEnabled).Methods("PUT")
	notif.HandleFunc("/test", notifHandler.SendTest).Methods("POST")
	notif.HandleFunc("/preferences", notifHandler.GetPreferences).Methods("GET")
	notif.HandleFunc("/preferences", notifHandler.UpdatePreferences).Methods("PUT")

	// Per-user notification preferences are self-service (not admin-only).
	protected.HandleFunc("/notifications/user-prefs", notifHandler.GetUserPrefs).Methods("GET")
	protected.HandleFunc("/notifications/user-prefs", notifHandler.UpdateUserPref).Methods("PUT")

	// Task system: list / run-now / enable-disable (admin only).
	taskHandler := rest.NewTaskHandler(taskSched)
	tasksR := r.PathPrefix("/api/tasks").Subrouter()
	tasksR.Use(authenticate)
	tasksR.Use(rest.AdminOnly)
	tasksR.HandleFunc("", taskHandler.List).Methods("GET")
	tasksR.HandleFunc("/{id}", taskHandler.Get).Methods("GET")
	tasksR.HandleFunc("/{id}/run", taskHandler.Run).Methods("POST")
	tasksR.HandleFunc("/{id}/enabled", taskHandler.SetEnabled).Methods("PUT")

	// Plugin management (admin-only). Installed-plugin data is real
	// (discovered from {data_dir}/plugins, persisted in plugin_instances);
	// market/repo endpoints stay stubbed until the marketplace lands.
	pluginHandler := rest.NewPluginHandler(pluginManager, marketSvc)
	pluginsR := r.PathPrefix("/api/plugins").Subrouter()
	pluginsR.Use(authenticate)
	pluginsR.Use(rest.AdminOnly)
	pluginsR.HandleFunc("", pluginHandler.List).Methods("GET")
	pluginsR.HandleFunc("/uninstalled", pluginHandler.UninstalledList).Methods("GET")
	pluginsR.HandleFunc("/market", pluginHandler.Market).Methods("GET")
	pluginsR.HandleFunc("/market/{name}", pluginHandler.MarketDetail).Methods("GET")
	pluginsR.HandleFunc("/install", pluginHandler.Install).Methods("POST")
	pluginsR.HandleFunc("/repos", pluginHandler.Repos).Methods("GET")
	pluginsR.HandleFunc("/repos", pluginHandler.AddRepo).Methods("POST")
	pluginsR.HandleFunc("/repos", pluginHandler.RemoveRepo).Methods("DELETE")
	pluginsR.HandleFunc("/{id}/enabled", pluginHandler.SetEnabled).Methods("PUT")
	pluginsR.HandleFunc("/{id}/config", pluginHandler.GetConfig).Methods("GET")
	pluginsR.HandleFunc("/{id}/config", pluginHandler.SetConfig).Methods("PUT")
	pluginsR.HandleFunc("/{id}/form", pluginHandler.GetForm).Methods("GET")
	pluginsR.HandleFunc("/{id}/page", pluginHandler.GetPage).Methods("GET")
	pluginsR.HandleFunc("/{id}/install", pluginHandler.InstallPlugin).Methods("POST")
	pluginsR.HandleFunc("/{id}/uninstall", pluginHandler.Uninstall).Methods("POST")
	pluginsR.HandleFunc("/{id}/update", pluginHandler.Update).Methods("POST")
	pluginsR.HandleFunc("/{id}/logs/stream", pluginHandler.LogsStream).Methods("GET")
	pluginsR.HandleFunc("/{id}", pluginHandler.Delete).Methods("DELETE")

	// Frontend static files (SPA)
	distDir := cfg.Server.WebDir
	if distDir == "" {
		distDir = "web/dist"
	}
	fs := http.FileServer(http.Dir(distDir))
	r.PathPrefix("/assets/").Handler(http.StripPrefix("/", fs))
	r.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			writeCodedError(w, http.StatusNotFound, domain.ErrNotFound)
			return
		}
		http.ServeFile(w, r, distDir+"/index.html")
	})
}

// buildPlatformProviders instantiates the enabled external music platforms.
// The NetEase provider is always built: it powers both the platform
// endpoints (when the platform is enabled) and the metadata recognition
// chain (when the metadata source is enabled), and both share one client so
// the cookie/anon session is common.
//
// The "netease platform enabled" state is the platform switch OR the
// metadata switch: enabling NetEase metadata implies the platform is
// available too. The returned provider is never nil.
func buildPlatformProviders(cfg *config.Config) (map[string]port.PlatformProvider, *netease.Provider) {
	providers := map[string]port.PlatformProvider{}

	platformEnabled := false
	for _, name := range cfg.Platforms.Enabled {
		if name == "netease" {
			platformEnabled = true
		}
	}
	if cfg.Platforms.Netease.Enabled {
		platformEnabled = true
	}

	client := netease.NewClient()
	// Pace outbound requests so sustained scans do not trip NetEase's
	// server-side throttle (code 405 操作频繁); 0 disables pacing.
	client.SetRateLimit(cfg.Platforms.Netease.RateLimit)
	if cfg.Platforms.Netease.Cookie != "" {
		client.SetCookie(cfg.Platforms.Netease.Cookie)
	}
	neteaseProvider := netease.NewProvider(client)

	if platformEnabled || cfg.Metadata.NeteaseEnabled {
		providers["netease"] = neteaseProvider
	}
	if platformEnabled {
		logger.Info("[platform] enabled: netease")
	}

	return providers, neteaseProvider
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Access-Control-Max-Age", "86400")

		if r.Method == "OPTIONS" {
			w.WriteHeader(204)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		logger.Info("[%s] %s %s %v", r.Method, r.URL.Path, middleware.ClientIP(r), time.Since(start))
	})
}

func (s *Server) Start() error {
	schedCtx, stopSched := context.WithCancel(context.Background())
	go s.sched.Start(schedCtx)

	go func() {
		logger.Info("[server] listening on %s", s.http.Addr)
		if err := s.http.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[server] listen error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("[server] shutting down...")
	stopSched()
	// End long-lived connections (SSE log streams today; the WebSocket hub
	// can join later) so http.Shutdown never waits for them.
	rest.CancelLongConns()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	s.vk.Close()
	err := s.http.Shutdown(ctx)
	// Stop plugins only after HTTP has drained: in-flight requests (plugin
	// data pages, notification channels) still depend on the processes, and
	// plugin shutdown needs its own time budget so it never eats the whole
	// ctx before http.Shutdown.
	s.plugins.Stop()
	// Join in-flight scheduled runs only after HTTP has drained: no further
	// RunNow calls can arrive, and any run still going (some task functions
	// ignore their ctx) must finish before logger.Close below.
	s.sched.Shutdown()
	logger.Close()
	return err
}

// settingsCacheTTL bounds how stale a cached server setting may be. Runtime
// admin changes apply within this window while hot paths (every NetEase API
// call, every cover registry build) avoid a synchronous DB read.
const settingsCacheTTL = 5 * time.Second

type settingsCacheEntry struct {
	value string
	at    time.Time
}

// cachedSettings is a per-key TTL cache for server_settings reads.
type cachedSettings struct {
	mu   sync.RWMutex
	vals map[string]settingsCacheEntry
	// refreshing marks keys with an in-flight DB refresh so concurrent
	// readers of the same stale key share one query and serve the cached
	// value meanwhile.
	refreshing map[string]bool
}

func newCachedSettings() *cachedSettings {
	return &cachedSettings{vals: make(map[string]settingsCacheEntry), refreshing: make(map[string]bool)}
}

// get returns the setting value for a (category, name), refreshing from the
// repo at most once per TTL window. The DB query runs outside the global lock
// so a slow or failing database cannot serialize every key's read; concurrent
// readers of the same stale key share the refresh and are served the cached
// value.
func (c *cachedSettings) get(repo *repository.SettingsRepo, category, key string) string {
	cacheKey := category + "." + key
	c.mu.RLock()
	e, ok := c.vals[cacheKey]
	c.mu.RUnlock()
	if ok && time.Since(e.at) < settingsCacheTTL {
		return e.value
	}

	c.mu.Lock()
	if e, ok := c.vals[cacheKey]; ok && time.Since(e.at) < settingsCacheTTL {
		c.mu.Unlock()
		return e.value // another goroutine refreshed while we waited
	}
	if c.refreshing[cacheKey] {
		stale := c.vals[cacheKey].value
		c.mu.Unlock()
		return stale // a refresh is in flight; serve the cached value
	}
	c.refreshing[cacheKey] = true
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	value, err := repo.Get(ctx, category, key)

	c.mu.Lock()
	delete(c.refreshing, cacheKey)
	if err != nil {
		if old, ok := c.vals[cacheKey]; ok {
			// Treat the TTL as a failure backoff: refresh entry.at so a
			// flaky DB does not force every hot-path read into the (up to
			// 2s) synchronous query path on each call.
			c.vals[cacheKey] = settingsCacheEntry{value: old.value, at: time.Now()}
			c.mu.Unlock()
			logger.Error("[server] settings %s read failed: %v (using cached value)", cacheKey, err)
			return old.value
		}
		// Back off on the empty value too (cold start / never-set keys): an
		// empty string is a safe "no override, use defaults" semantic, and
		// caching it prevents every hot-path read from paying the 2s query
		// during a DB outage.
		c.vals[cacheKey] = settingsCacheEntry{value: "", at: time.Now()}
		c.mu.Unlock()
		logger.Error("[server] settings %s read failed: %v", cacheKey, err)
		return ""
	}
	c.vals[cacheKey] = settingsCacheEntry{value: value, at: time.Now()}
	c.mu.Unlock()
	return value
}

// getMany returns the values for the given names within one category,
// refreshing every stale key in ONE database query with a single timeout
// (instead of one query per key). The registry build reads four keys, so a
// cold cache backed by a failing DB would otherwise serialize up to four 2s
// timeouts (8s worst case) on a hot path. Only non-empty values are returned:
// an empty (or absent, or failed-read) setting is the "no override" case and
// is kept out of the map, so a key's presence in the result is stable across
// calls regardless of cache state.
func (c *cachedSettings) getMany(repo *repository.SettingsRepo, category string, keys ...string) map[string]string {
	out := make(map[string]string, len(keys))
	c.mu.RLock()
	var stale []string
	for _, k := range keys {
		if e, ok := c.vals[category+"."+k]; ok && time.Since(e.at) < settingsCacheTTL {
			if e.value != "" {
				out[k] = e.value
			}
		} else {
			stale = append(stale, k)
		}
	}
	c.mu.RUnlock()
	if len(stale) == 0 {
		return out
	}

	c.mu.Lock()
	var toQuery []string
	for _, k := range stale {
		cacheKey := category + "." + k
		if e, ok := c.vals[cacheKey]; ok && time.Since(e.at) < settingsCacheTTL {
			if e.value != "" {
				out[k] = e.value // another goroutine refreshed it while we waited
			}
			continue
		}
		if c.refreshing[cacheKey] {
			if v := c.vals[cacheKey].value; v != "" {
				out[k] = v // a refresh is in flight; serve the cached value
			}
			continue
		}
		c.refreshing[cacheKey] = true
		toQuery = append(toQuery, k)
	}
	c.mu.Unlock()
	if len(toQuery) == 0 {
		return out
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	values, err := repo.GetMany(ctx, category, toQuery)

	c.mu.Lock()
	for _, k := range toQuery {
		cacheKey := category + "." + k
		delete(c.refreshing, cacheKey)
		if err == nil {
			// An empty value is the same "no override" as a missing key and is
			// kept out of the returned map (but cached), so presence is stable
			// across calls instead of flipping once the entry is cached.
			if v, ok := values[k]; ok {
				if v != "" {
					out[k] = v
				}
				c.vals[cacheKey] = settingsCacheEntry{value: v, at: time.Now()}
			} else {
				c.vals[cacheKey] = settingsCacheEntry{value: "", at: time.Now()}
			}
			continue
		}
		// On failure reuse the cached value (or empty) and back off so a flaky
		// DB does not force every hot-path read into the query path.
		old := c.vals[cacheKey]
		if old.value != "" {
			out[k] = old.value
		}
		c.vals[cacheKey] = settingsCacheEntry{value: old.value, at: time.Now()}
	}
	c.mu.Unlock()
	if err != nil {
		logger.Error("[server] settings batch read failed for %d key(s): %v", len(toQuery), err)
	}
	return out
}
