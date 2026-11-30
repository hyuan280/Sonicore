package lyrics

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPriorityBit(t *testing.T) {
	tests := []struct {
		priority int
		want     int
	}{
		{PriorityEmbedded, 1},
		{PrioritySidecar, 2},
		{PriorityNetwork, 4},
		{PriorityUser, 8},
	}

	for _, tt := range tests {
		t.Run(string(rune('0'+tt.priority)), func(t *testing.T) {
			assert.Equal(t, tt.want, PriorityBit(tt.priority))
		})
	}
}

func TestDetectFormat(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"lrc with timestamp", "[00:12.34]Line one\n[00:20.00]Line two", "lrc"},
		{"lrc with millisecond timestamp", "[00:16.250]Line", "lrc"},
		{"millisecond timestamp too long is txt", "[00:16.2500]Line", "txt"},
		{"lrc with no leading zeros", "[1:02.00]Line", "lrc"},
		{"lrc with metadata tags", "[ti:Some Song]\n[00:05.00]Hello", "lrc"},
		{"lrc detected on any line", "Just a line\n[00:12.34]not lrc", "lrc"},
		{"empty content", "", "txt"},
		{"blank lines only", "\n\n  \n", "txt"},
		{"single bracket without time", "[not-a-time]line", "txt"},
		{"bracket too long", "[00:12.3456789 extra]line", "txt"},
		{"no brackets", "Just plain lyrics", "txt"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, detectFormat(tt.content))
		})
	}
}

func TestStoreSaveGetRoundTrip(t *testing.T) {
	store := NewStore(t.TempDir())
	content := "[00:01.00]Hello world\n[00:05.00]Second line"

	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PrioritySidecar, content))

	got, priority, format, actualMask, err := store.Get("lib-1", "track-1", PriorityBit(PrioritySidecar))
	require.NoError(t, err)
	assert.Equal(t, content, got)
	assert.Equal(t, PrioritySidecar, priority)
	assert.Equal(t, "lrc", format)
	assert.Equal(t, PriorityBit(PrioritySidecar), actualMask)
}

func TestStoreSaveOverwritesSamePriority(t *testing.T) {
	store := NewStore(t.TempDir())

	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "first"))
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "second"))

	got, _, _, _, err := store.Get("lib-1", "track-1", PriorityBit(PriorityUser))
	require.NoError(t, err)
	assert.Equal(t, "second", got)
}

func TestStoreGetPriorityOrder(t *testing.T) {
	store := NewStore(t.TempDir())

	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityEmbedded, "embedded"))
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityNetwork, "network"))
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "user"))

	mask := PriorityBit(PriorityEmbedded) | PriorityBit(PriorityNetwork) | PriorityBit(PriorityUser)
	got, priority, _, actualMask, err := store.Get("lib-1", "track-1", mask)
	require.NoError(t, err)
	assert.Equal(t, "user", got)
	assert.Equal(t, PriorityUser, priority)
	assert.Equal(t, mask, actualMask, "all present priorities should be reported")
}

func TestStoreGetHonorsMask(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "user"))
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityNetwork, "network"))

	got, priority, _, _, err := store.Get("lib-1", "track-1", PriorityBit(PriorityNetwork))
	require.NoError(t, err)
	assert.Equal(t, "network", got)
	assert.Equal(t, PriorityNetwork, priority)
}

func TestStoreGetReportsMissingMaskBits(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "user"))

	_, _, _, actualMask, err := store.Get("lib-1", "track-1", PriorityBit(PriorityUser)|PriorityBit(PrioritySidecar))
	require.NoError(t, err)
	assert.Equal(t, PriorityBit(PriorityUser), actualMask, "mask bit without file should be reported missing")
}

func TestStoreGetNotFound(t *testing.T) {
	store := NewStore(t.TempDir())

	_, _, _, _, err := store.Get("lib-1", "missing", PriorityBit(PriorityUser))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no lyrics found")
}

func TestStoreGetAcrossLibraries(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "lib1 content"))
	require.NoError(t, store.Save(context.Background(), "lib-2", "track-1", PriorityUser, "lib2 content"))

	got, _, _, _, err := store.Get("lib-2", "track-1", PriorityBit(PriorityUser))
	require.NoError(t, err)
	assert.Equal(t, "lib2 content", got)
}

func TestStoreDelete(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "content"))

	require.NoError(t, store.Delete("lib-1", "track-1", PriorityUser))
	_, _, _, _, err := store.Get("lib-1", "track-1", PriorityBit(PriorityUser))
	require.Error(t, err)
}

func TestStoreDeleteMissingFile(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.Delete("lib-1", "track-1", PriorityUser))
}

func TestStoreDeleteAll(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "user"))
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityNetwork, "network"))
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-2", PriorityUser, "other"))

	require.NoError(t, store.DeleteAll("lib-1", "track-1"))

	_, _, _, _, err := store.Get("lib-1", "track-1", PriorityBit(PriorityUser)|PriorityBit(PriorityNetwork))
	require.Error(t, err)

	got, _, _, _, err := store.Get("lib-1", "track-2", PriorityBit(PriorityUser))
	require.NoError(t, err)
	assert.Equal(t, "other", got)
}

func TestStoreFilesArePidIsolated(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "user txt"))
	require.NoError(t, store.Save(context.Background(), "lib-1", "track-1", PriorityUser, "[00:01.00]user lrc"))

	files, err := os.ReadDir(filepath.Join(dir, "lib-1"))
	require.NoError(t, err)
	assert.Len(t, files, 1, "same priority should leave only one file")
	assert.Equal(t, "track-1_p3.lyrics", files[0].Name())
}

func TestPublishedLyricsWinsOverStaleExtensions(t *testing.T) {
	store := NewStore(t.TempDir())
	for _, tc := range []struct{ text, format, staleExt string }{
		{"[00:01.00]timed", "lrc", "txt"},
		{"plain", "txt", "lrc"},
	} {
		require.NoError(t, store.Save(t.Context(), "lib", "track", PrioritySidecar, tc.text))
		// Simulate a legacy file that could not be removed during publication.
		require.NoError(t, os.WriteFile(filepath.Join(store.Dir(), "lib", "track_p1."+tc.staleExt), []byte("stale"), 0600))
		text, format, err := store.ReadSlot("lib", "track", PrioritySidecar)
		require.NoError(t, err)
		assert.Equal(t, tc.text, text)
		assert.Equal(t, tc.format, format)
	}
}

func TestSaveUserCancellationAfterRegistrationDoesNotPublish(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.Save(t.Context(), "lib", "track", PriorityUser, "old"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := store.SaveUser(ctx, "lib", "track", "[00:12.34]literal text", "txt", UserPublication{Register: func() error {
		text, _, err := store.ReadSlot("lib", "track", PriorityUser)
		require.NoError(t, err)
		require.Equal(t, "old", text)
		cancel()
		return nil
	}})
	require.ErrorIs(t, err, context.Canceled)
	text, format, err := store.ReadSlot("lib", "track", PriorityUser)
	require.NoError(t, err)
	assert.Equal(t, "old", text)
	assert.Equal(t, "txt", format)
	files, err := os.ReadDir(filepath.Join(store.Dir(), "lib"))
	require.NoError(t, err)
	assert.Len(t, files, 1)
}

func TestCleanStaleLyricsTempsDuringRegistration(t *testing.T) {
	store := NewStore(t.TempDir())
	require.NoError(t, store.SaveUser(t.Context(), "lib", "track", "text", "txt", UserPublication{Register: func() error {
		// Force even the active temp to qualify by age.
		require.NoError(t, store.CleanStaleTemps("lib", time.Now().Add(time.Hour)))
		return nil
	}}))
	text, _, err := store.ReadSlot("lib", "track", PriorityUser)
	require.NoError(t, err)
	assert.Equal(t, "text", text)
}

func TestLyricsLockWaitCanBeCanceled(t *testing.T) {
	store := NewStore(t.TempDir())
	for _, holdLibrary := range []bool{true, false} {
		var unlock func()
		var err error
		if holdLibrary {
			unlock, err = store.LockLibrary(t.Context(), "lib")
		} else {
			unlock, err = store.LockTrack(t.Context(), "lib", "track")
		}
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		_, err = store.LockTrack(ctx, "lib", "track")
		cancel()
		unlock()
		require.ErrorIs(t, err, context.DeadlineExceeded)
		unlock, err = store.LockLibrary(t.Context(), "lib")
		require.NoError(t, err)
		unlock()
	}
}

func TestSaveUserRollsBackRegistrationWhenRenameFails(t *testing.T) {
	store := NewStore(t.TempDir())
	target := filepath.Join(store.Dir(), "lib", "track_p3.lyrics")
	require.NoError(t, os.MkdirAll(target, 0755))
	registered := false
	err := store.SaveUser(t.Context(), "lib", "track", "lyrics", "txt", UserPublication{
		Register: func() error { registered = true; return nil },
		Rollback: func() error { registered = false; return nil },
	})
	require.Error(t, err)
	assert.False(t, registered)
}

func TestTrackDeletionWaitsForLyricsPublication(t *testing.T) {
	store := NewStore(t.TempDir())
	otherInstance := NewStore(store.Dir())
	registering := make(chan struct{})
	proceed := make(chan struct{})
	saved := make(chan error, 1)
	go func() {
		saved <- store.SaveUser(t.Context(), "lib", "track", "user lyrics", "txt", UserPublication{Register: func() error {
			close(registering)
			<-proceed
			return nil
		}})
	}()
	defer func() {
		select {
		case <-proceed:
		default:
			close(proceed)
		}
	}()
	<-registering
	deleted := make(chan error, 1)
	go func() {
		unlock, err := otherInstance.LockTrack(t.Context(), "lib", "track")
		if err != nil {
			deleted <- err
			return
		}
		defer unlock()
		deleted <- otherInstance.DeleteAll("lib", "track")
	}()
	// Other tracks can still save while this registration waits.
	require.NoError(t, store.Save(t.Context(), "lib", "other", PriorityNetwork, "other lyrics"))
	close(proceed)
	require.NoError(t, <-saved)
	require.NoError(t, <-deleted)
	_, _, err := store.ReadSlot("lib", "track", PriorityUser)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestCleanStaleLyricsTempsKeepsRecentFiles(t *testing.T) {
	store := NewStore(t.TempDir())
	dir := filepath.Join(store.Dir(), "lib")
	require.NoError(t, os.MkdirAll(dir, 0755))
	old := filepath.Join(dir, ".lyrics-abandoned")
	recent := filepath.Join(dir, ".lyrics-recent")
	for _, path := range []string{old, recent} {
		require.NoError(t, os.WriteFile(path, nil, 0600))
	}
	now := time.Now()
	require.NoError(t, os.Chtimes(old, now.Add(-48*time.Hour), now.Add(-48*time.Hour)))
	require.NoError(t, store.CleanStaleTemps("lib", now.Add(-24*time.Hour)))
	assert.NoFileExists(t, old)
	assert.FileExists(t, recent)
}
