package config

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"
)

type Config struct {
	Server       ServerConfig       `mapstructure:"server"`
	Database     DatabaseConfig     `mapstructure:"database"`
	Redis        RedisConfig        `mapstructure:"redis"`
	Data         DataConfig         `mapstructure:"data"`
	JWT          JWTConfig          `mapstructure:"jwt"`
	Log          LogConfig          `mapstructure:"log"`
	Audio        AudioConfig        `mapstructure:"audio"`
	Metadata     MetadataConfig     `mapstructure:"metadata"`
	Platforms    PlatformsConfig    `mapstructure:"platforms"`
	Notification NotificationConfig `mapstructure:"notification"`
}

type NotificationConfig struct {
	Email EmailConfig `mapstructure:"email"`
}

type EmailConfig struct {
	Enabled     bool   `mapstructure:"enabled"`
	SMTPHost    string `mapstructure:"smtp_host"`
	SMTPPort    int    `mapstructure:"smtp_port"`
	Username    string `mapstructure:"username"`
	Password    string `mapstructure:"password"`
	FromAddress string `mapstructure:"from_address"`
	FromName    string `mapstructure:"from_name"`
	TLS         bool   `mapstructure:"tls"`
	IMAPHost    string `mapstructure:"imap_host"`
	IMAPPort    int    `mapstructure:"imap_port"`
	IMAPEnabled bool   `mapstructure:"imap_enabled"`
}

// PlatformsConfig controls external music platform integration.
type PlatformsConfig struct {
	Enabled []string              `mapstructure:"enabled"`
	Netease NeteasePlatformConfig `mapstructure:"netease"`
}

type NeteasePlatformConfig struct {
	Enabled bool   `mapstructure:"enabled"`
	Cookie  string `mapstructure:"cookie"`
	// RateLimit paces outbound requests (requests/second; <= 0 disables) so
	// scans do not trip NetEase's server-side throttle (code 405 操作频繁).
	RateLimit int `mapstructure:"rate_limit"`
}

type MetadataConfig struct {
	MusicBrainzEnabled    bool   `mapstructure:"musicbrainz_enabled"`
	MusicBrainzAPIURL     string `mapstructure:"musicbrainz_api_url"`
	MusicBrainzRateLimit  int    `mapstructure:"musicbrainz_rate_limit"`
	MusicBrainzAppName    string `mapstructure:"musicbrainz_app_name"`
	MusicBrainzAppVersion string `mapstructure:"musicbrainz_app_version"`
	NeteaseEnabled        bool   `mapstructure:"netease_enabled"`
}

type ServerConfig struct {
	Host           string   `mapstructure:"host"`
	Port           int      `mapstructure:"port"`
	BaseURL        string   `mapstructure:"base_url"`
	WebDir         string   `mapstructure:"web_dir"`
	TrustedProxies []string `mapstructure:"trusted_proxies"`
}

type DatabaseConfig struct {
	Host     string `mapstructure:"host"`
	Port     int    `mapstructure:"port"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	DBName   string `mapstructure:"dbname"`
	SSLMode  string `mapstructure:"sslmode"`
}

type RedisConfig struct {
	Host      string `mapstructure:"host"`
	Port      int    `mapstructure:"port"`
	Password  string `mapstructure:"password"`
	DB        int    `mapstructure:"db"`
	KeyPrefix string `mapstructure:"key_prefix"`
}

type DataConfig struct {
	MusicDir  string `mapstructure:"music_dir"`
	DataDir   string `mapstructure:"data_dir"`
	ImagesDir string `mapstructure:"images_dir"`
	CacheDir  string `mapstructure:"cache_dir"`
	LyricsDir string `mapstructure:"lyrics_dir"`
}

const (
	defaultDataDir   = "/opt/sonicore/data"
	defaultImagesDir = defaultDataDir + "/images"
	defaultCacheDir  = defaultDataDir + "/cache"
	defaultLyricsDir = defaultDataDir + "/lyrics"
)

// WithStorageDefaults resolves empty storage roots before any paths are joined.
func (c DataConfig) WithStorageDefaults() DataConfig {
	if strings.TrimSpace(c.DataDir) == "" {
		c.DataDir = defaultDataDir
	}
	if strings.TrimSpace(c.ImagesDir) == "" {
		c.ImagesDir = defaultImagesDir
	}
	if strings.TrimSpace(c.CacheDir) == "" {
		c.CacheDir = defaultCacheDir
	}
	if strings.TrimSpace(c.LyricsDir) == "" {
		c.LyricsDir = defaultLyricsDir
	}
	return c
}

type JWTConfig struct {
	Secret            string `mapstructure:"secret"`
	Expiration        string `mapstructure:"expiration"`
	RefreshExpiration string `mapstructure:"refresh_expiration"`
}

// JWTSecretPlaceholder is the shipped jwt.secret default (also in
// config.example.toml). It is publicly known, so the encryption layer
// (secrets.New) rejects it outright; keeping it here keeps the config
// package as the single source of truth (infra packages depend on config,
// not the other way round).
const JWTSecretPlaceholder = "change-me-in-production-0123456789abcdef0123456789"

type AudioConfig struct {
	PulseServer string `mapstructure:"pulse_server"`
}

type LogConfig struct {
	Level      string `mapstructure:"level"`
	Format     string `mapstructure:"format"`
	FileOutput bool   `mapstructure:"file_output"`
	FilePath   string `mapstructure:"file_path"`
	MaxSize    int    `mapstructure:"max_size"`
	MaxAge     int    `mapstructure:"max_age"`
	MaxBackups int    `mapstructure:"max_backups"`
}

func (d DatabaseConfig) DSN() string {
	return fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		d.Host, d.Port, d.User, d.Password, d.DBName, d.SSLMode,
	)
}

func (r RedisConfig) Addr() string {
	return fmt.Sprintf("%s:%d", r.Host, r.Port)
}

func Load() *Config {
	v := viper.New()
	v.SetConfigName("config")
	v.SetConfigType("toml")
	v.AddConfigPath(".")
	v.AddConfigPath("/etc/sonicore")
	v.AddConfigPath("$HOME/.sonicore")
	v.AddConfigPath("/opt/opencode/work/Sonicore")

	v.SetDefault("server.host", "0.0.0.0")
	v.SetDefault("server.port", 4530)
	v.SetDefault("server.base_url", "http://localhost:4530")
	v.SetDefault("server.web_dir", "web/dist")
	v.SetDefault("server.trusted_proxies", []string{})
	v.SetDefault("database.host", "localhost")
	v.SetDefault("database.port", 5432)
	v.SetDefault("database.user", "sonicore")
	v.SetDefault("database.password", "sonicore")
	v.SetDefault("database.dbname", "sonicore")
	v.SetDefault("database.sslmode", "disable")
	v.SetDefault("redis.host", "localhost")
	v.SetDefault("redis.port", 6379)
	v.SetDefault("redis.password", "")
	v.SetDefault("redis.db", 0)
	v.SetDefault("redis.key_prefix", "sonicore:")
	v.SetDefault("data.music_dir", "/opt/sonicore/music")
	v.SetDefault("data.data_dir", defaultDataDir)
	v.SetDefault("data.images_dir", defaultImagesDir)
	v.SetDefault("data.cache_dir", defaultCacheDir)
	v.SetDefault("data.lyrics_dir", defaultLyricsDir)
	v.SetDefault("jwt.secret", JWTSecretPlaceholder)
	v.SetDefault("jwt.expiration", "24h")
	v.SetDefault("jwt.refresh_expiration", "720h")
	v.SetDefault("log.level", "info")
	v.SetDefault("log.format", "console")
	v.SetDefault("log.file_output", true)
	v.SetDefault("log.file_path", "")
	v.SetDefault("log.max_size", 100)
	v.SetDefault("log.max_age", 30)
	v.SetDefault("log.max_backups", 7)

	v.SetDefault("metadata.musicbrainz_enabled", false)
	v.SetDefault("metadata.musicbrainz_api_url", "https://musicbrainz.org/ws/2")
	v.SetDefault("metadata.musicbrainz_rate_limit", 1)
	v.SetDefault("metadata.musicbrainz_app_name", "Sonicore")
	v.SetDefault("metadata.musicbrainz_app_version", "0.1.0")
	v.SetDefault("metadata.netease_enabled", false)

	v.SetDefault("platforms.enabled", []string{})
	v.SetDefault("platforms.netease.enabled", false)
	v.SetDefault("platforms.netease.cookie", "")
	v.SetDefault("platforms.netease.rate_limit", 1)

	v.SetDefault("notification.email.enabled", false)
	v.SetDefault("notification.email.smtp_host", "")
	v.SetDefault("notification.email.smtp_port", 587)
	v.SetDefault("notification.email.username", "")
	v.SetDefault("notification.email.password", "")
	v.SetDefault("notification.email.from_address", "")
	v.SetDefault("notification.email.from_name", "Sonicore")
	v.SetDefault("notification.email.tls", true)
	v.SetDefault("notification.email.imap_host", "")
	v.SetDefault("notification.email.imap_port", 993)
	v.SetDefault("notification.email.imap_enabled", false)

	v.AutomaticEnv()
	v.SetEnvPrefix("SONICORE")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			fmt.Fprintf(os.Stderr, "warning: config error: %v\n", err)
		}
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		fmt.Fprintf(os.Stderr, "warning: config unmarshal error: %v\n", err)
	}

	cfg.Data = cfg.Data.WithStorageDefaults()
	return &cfg
}

// CoverPreviewDir is the cache directory used to stage cover previews.
func CoverPreviewDir(cacheDir string) string {
	return filepath.Join(cacheDir, "images", "cover-previews")
}

type SystemWarning struct {
	Severity  string `json:"severity"`
	Path      string `json:"path,omitempty"`
	Message   string `json:"message"`
	LibraryID string `json:"library_id,omitempty"`
}

const (
	SeverityInfo    = "info"
	SeverityWarning = "warning"
	SeverityError   = "error"
)

// InitDirs creates storage and reports failures without blocking startup.
// Music library paths are not included because scans support read-only mounts.
func (c *Config) InitDirs() []SystemWarning {
	return c.CheckStorageDirs(context.Background())
}

func (c *Config) CheckStorageDirs(ctx context.Context) []SystemWarning {
	var warnings []SystemWarning
	if ctx.Err() != nil {
		return warnings
	}
	// The data root can be read-only when its writable children are mounted
	// separately. Logs and installed plugins retain their own error handling.
	if err := os.MkdirAll(c.Data.DataDir, 0755); err != nil {
		warnings = append(warnings, SystemWarning{Severity: SeverityError, Path: c.Data.DataDir, Message: err.Error()})
	}
	if ctx.Err() != nil {
		return warnings
	}
	if err := InitWritableDir(c.Data.CacheDir); err != nil {
		warnings = append(warnings, SystemWarning{Severity: SeverityInfo, Path: c.Data.CacheDir, Message: err.Error()})
	}
	dirs := []string{c.Data.ImagesDir, c.Data.LyricsDir}
	if c.Data.ImagesDir != "" {
		dirs = append(dirs, filepath.Join(c.Data.ImagesDir, "artist"), filepath.Join(c.Data.ImagesDir, "album"))
	}
	if c.Data.CacheDir != "" {
		plugins := filepath.Join(c.Data.CacheDir, "plugins")
		dirs = append(dirs,
			filepath.Join(c.Data.CacheDir, "transcode"),
			CoverPreviewDir(c.Data.CacheDir),
			plugins, filepath.Join(plugins, "repos"), filepath.Join(plugins, "downloads"),
		)
	}
	for _, dir := range dirs {
		if ctx.Err() != nil {
			break
		}
		if err := InitWritableDir(dir); err != nil {
			warnings = append(warnings, SystemWarning{Severity: SeverityError, Path: dir, Message: err.Error()})
			continue
		}
		if ctx.Err() == nil && c.Data.CacheDir != "" && (dir == filepath.Join(c.Data.CacheDir, "transcode") || dir == CoverPreviewDir(c.Data.CacheDir)) {
			if err := CheckReadableDir(dir); err != nil {
				warnings = append(warnings, SystemWarning{Severity: SeverityError, Path: dir, Message: err.Error()})
			}
		}
	}
	return warnings
}

// CheckReadableDir verifies directory enumeration without reading all entries.
func CheckReadableDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("read directory %q: %w", dir, err)
	}
	defer f.Close()
	if _, err := f.ReadDir(1); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read directory %q: %w", dir, err)
	}
	return nil
}

func (c LogConfig) OutputPath(dataDir string) string {
	if c.FilePath != "" {
		return c.FilePath
	}
	return filepath.Join(dataDir, "log", "sonicore.log")
}

// InitWritableDir creates a directory with mode 0755 (subject to umask) and
// verifies that the process can write to it without changing existing modes.
func InitWritableDir(dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create directory %q: %w", dir, err)
	}
	return CheckWritableDir(dir)
}

// CheckWritableDir probes an existing directory without creating it.
func CheckWritableDir(dir string) error {
	// MkdirAll succeeds for an existing read-only directory. Exercise the
	// filesystem as the running process so ACLs and read-only mounts apply.
	file, err := os.CreateTemp(dir, ".sonicore-write-check-*")
	if err != nil {
		return fmt.Errorf("write check for directory %q: %w", dir, err)
	}
	_, writeErr := file.WriteString("\n")
	closeErr := file.Close()
	removeErr := os.Remove(file.Name())
	if err := errors.Join(writeErr, closeErr, removeErr); err != nil {
		return fmt.Errorf("write check for directory %q: %w", dir, err)
	}
	return nil
}
