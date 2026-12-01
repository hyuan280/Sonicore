package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStorageDefaultsUseAbsolutePaths(t *testing.T) {
	got := (DataConfig{ImagesDir: " ", DataDir: "/custom"}).WithStorageDefaults()
	assert.Equal(t, "/custom", got.DataDir)
	assert.Equal(t, "/opt/sonicore/data/images", got.ImagesDir)
	assert.Equal(t, "/opt/sonicore/data/cache", got.CacheDir)
	assert.Equal(t, "/opt/sonicore/data/lyrics", got.LyricsDir)
}

func TestStorageChecksCacheDirectoriesCanBeEnumerated(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}
	base := t.TempDir()
	cfg := &Config{Data: DataConfig{
		DataDir: base, ImagesDir: filepath.Join(base, "images"),
		CacheDir: filepath.Join(base, "cache"), LyricsDir: filepath.Join(base, "lyrics"),
	}}
	require.Empty(t, cfg.InitDirs())
	dirs := []string{filepath.Join(cfg.Data.CacheDir, "transcode"), CoverPreviewDir(cfg.Data.CacheDir)}
	for _, dir := range dirs {
		require.NoError(t, os.Chmod(dir, 0300))
		t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0755)) })
		require.NoError(t, CheckWritableDir(dir))
	}
	warnings := cfg.InitDirs()
	require.Len(t, warnings, len(dirs))
	for i, dir := range dirs {
		assert.Equal(t, dir, warnings[i].Path)
		assert.Equal(t, SeverityError, warnings[i].Severity)
		assert.Contains(t, warnings[i].Message, "read directory")
	}
}

func TestDatabaseConfigDSN(t *testing.T) {
	cfg := DatabaseConfig{
		Host:     "db.example.com",
		Port:     5432,
		User:     "sonicore",
		Password: "s3cret",
		DBName:   "music",
		SSLMode:  "require",
	}
	assert.Equal(t,
		"host=db.example.com port=5432 user=sonicore password=s3cret dbname=music sslmode=require",
		cfg.DSN())
}

func TestDatabaseConfigDSNDefaults(t *testing.T) {
	cfg := DatabaseConfig{Host: "localhost", Port: 15432, User: "u", DBName: "d"}
	assert.Equal(t,
		"host=localhost port=15432 user=u password= dbname=d sslmode=",
		cfg.DSN())
}

func TestRedisConfigAddr(t *testing.T) {
	tests := []struct {
		name string
		cfg  RedisConfig
		want string
	}{
		{"default port", RedisConfig{Host: "localhost", Port: 6379}, "localhost:6379"},
		{"custom port", RedisConfig{Host: "redis.internal", Port: 16380}, "redis.internal:16380"},
		{"empty host", RedisConfig{Port: 6379}, ":6379"},
		{"zero port", RedisConfig{Host: "localhost"}, "localhost:0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.cfg.Addr())
		})
	}
}

func TestConfigInitDirs(t *testing.T) {
	base := t.TempDir()
	cfg := &Config{
		Data: DataConfig{
			DataDir:   filepath.Join(base, "data"),
			ImagesDir: filepath.Join(base, "data", "images"),
			CacheDir:  filepath.Join(base, "data", "cache"),
			LyricsDir: filepath.Join(base, "data", "lyrics"),
		},
	}

	require.Empty(t, cfg.InitDirs())
	for _, dir := range []string{
		cfg.Data.DataDir, cfg.Data.ImagesDir, cfg.Data.CacheDir, cfg.Data.LyricsDir,
		filepath.Join(cfg.Data.ImagesDir, "artist"),
		filepath.Join(cfg.Data.ImagesDir, "album"),
		filepath.Join(cfg.Data.CacheDir, "transcode"),
		filepath.Join(cfg.Data.CacheDir, "images", "cover-previews"),
		filepath.Join(cfg.Data.CacheDir, "plugins"),
		filepath.Join(cfg.Data.CacheDir, "plugins", "repos"),
		filepath.Join(cfg.Data.CacheDir, "plugins", "downloads"),
	} {
		info, err := os.Stat(dir)
		require.NoError(t, err, "dir %s should exist", dir)
		assert.True(t, info.IsDir(), "%s should be a directory", dir)
		probes, err := filepath.Glob(filepath.Join(dir, ".sonicore-write-check-*"))
		require.NoError(t, err)
		assert.Empty(t, probes)
	}
}

func TestConfigInitDirsIdempotent(t *testing.T) {
	base := t.TempDir()
	cfg := &Config{
		Data: DataConfig{
			DataDir:   filepath.Join(base, "data"),
			ImagesDir: filepath.Join(base, "data", "images"),
			CacheDir:  filepath.Join(base, "data", "cache"),
			LyricsDir: filepath.Join(base, "data", "lyrics"),
		},
	}

	require.Empty(t, cfg.InitDirs())
	require.Empty(t, cfg.InitDirs())
}

func TestConfigInitDirsFailure(t *testing.T) {
	base := t.TempDir()
	blockingFile := filepath.Join(base, "blocked")
	require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0644))

	cfg := &Config{
		Data: DataConfig{
			DataDir:   filepath.Join(blockingFile, "data"),
			ImagesDir: filepath.Join(base, "ok"),
		},
	}

	warnings := cfg.InitDirs()
	require.NotEmpty(t, warnings)
	assert.Equal(t, SeverityError, warnings[0].Severity)
	assert.Equal(t, cfg.Data.DataDir, warnings[0].Path)

	_, statErr := os.Stat(filepath.Join(base, "ok"))
	assert.NoError(t, statErr, "unaffected dirs should still be created")
}

func TestConfigInitDirsPermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to directories without write permission bits")
	}
	for _, relativePath := range []string{".", "images/artist", "cache", "cache/images/cover-previews", "cache/plugins/downloads"} {
		t.Run(relativePath, func(t *testing.T) {
			base := t.TempDir()
			cfg := &Config{Data: DataConfig{
				DataDir:   base,
				ImagesDir: filepath.Join(base, "images"),
				CacheDir:  filepath.Join(base, "cache"),
				LyricsDir: filepath.Join(base, "lyrics"),
			}}
			require.Empty(t, cfg.InitDirs())
			dir := filepath.Join(base, relativePath)
			require.NoError(t, os.Chmod(dir, 0555))
			t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, 0755)) })

			warnings := cfg.InitDirs()
			if relativePath == "." {
				require.Empty(t, warnings)
				return
			}
			require.Len(t, warnings, 1)
			assert.Equal(t, dir, warnings[0].Path)
			wantSeverity := SeverityError
			if relativePath == "cache" {
				wantSeverity = SeverityInfo
			}
			assert.Equal(t, wantSeverity, warnings[0].Severity)
		})
	}
}
