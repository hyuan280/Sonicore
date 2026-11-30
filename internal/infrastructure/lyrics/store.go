package lyrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var ErrTooLarge = errors.New("lyrics exceed size limit")
var ErrCorruptSlot = errors.New("invalid published lyrics file")

// Scanner reloads can create separate Store instances for the same directory.
var tempFilesMu sync.Mutex
var activeTemps = make(map[string]struct{})

type fileLock struct {
	users, readers, waitingWriters int
	writer                         bool
	changed                        chan struct{}
}

var fileLocksMu sync.Mutex
var fileLocks = make(map[string]*fileLock)

func lockFiles(ctx context.Context, key string, shared bool) (func(), error) {
	fileLocksMu.Lock()
	lock := fileLocks[key]
	if lock == nil {
		lock = &fileLock{changed: make(chan struct{})}
		fileLocks[key] = lock
	}
	lock.users++
	if !shared {
		lock.waitingWriters++
	}
	notify := func() {
		lock.users--
		if lock.users == 0 {
			delete(fileLocks, key)
		}
		close(lock.changed)
		lock.changed = make(chan struct{})
	}
	for {
		if err := ctx.Err(); err != nil {
			if !shared {
				lock.waitingWriters--
			}
			notify()
			fileLocksMu.Unlock()
			return nil, err
		}
		if !lock.writer && ((shared && lock.waitingWriters == 0) || (!shared && lock.readers == 0)) {
			break
		}
		changed := lock.changed
		fileLocksMu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		fileLocksMu.Lock()
	}
	if shared {
		lock.readers++
	} else {
		lock.waitingWriters--
		lock.writer = true
	}
	fileLocksMu.Unlock()
	return func() {
		fileLocksMu.Lock()
		if shared {
			lock.readers--
		} else {
			lock.writer = false
		}
		notify()
		fileLocksMu.Unlock()
	}, nil
}

func (s *Store) LockLibrary(ctx context.Context, libraryID string) (func(), error) {
	return lockFiles(ctx, filepath.Join(s.dir, libraryID), false)
}

func (s *Store) LockTrack(ctx context.Context, libraryID, trackID string) (func(), error) {
	dir := filepath.Join(s.dir, libraryID)
	unlockLibrary, err := lockFiles(ctx, dir, true)
	if err != nil {
		return nil, err
	}
	unlockTrack, err := lockFiles(ctx, filepath.Join(dir, trackID), false)
	if err != nil {
		unlockLibrary()
		return nil, err
	}
	return func() {
		unlockTrack()
		unlockLibrary()
	}, nil
}

const (
	PriorityEmbedded = 0
	PrioritySidecar  = 1
	PriorityNetwork  = 2
	PriorityUser     = 3
)

func PriorityBit(priority int) int {
	return 1 << uint(priority)
}

type Store struct {
	dir string
}

func NewStore(dir string) *Store {
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	return &Store{dir: dir}
}

func (s *Store) Dir() string {
	return s.dir
}

// Save replaces the lyrics for this priority only after the new file is ready.
func (s *Store) Save(ctx context.Context, libraryID, trackID string, priority int, content string) error {
	return s.save(ctx, libraryID, trackID, priority, content, detectFormat(content), UserPublication{})
}

// UserPublication hooks run under the track lock. Rollback reverses only the
// registration performed by this publication.
type UserPublication struct {
	Check    func() error
	Register func() error
	Rollback func() error
}

// SaveUser registers the source only after staging the whole file, and
// publishes the file only after registration succeeds. If interrupted between
// registration and publication, readers keep using the old file or fall back
// to another source; a mask bit alone never makes lyrics available.
func (s *Store) SaveUser(ctx context.Context, libraryID, trackID, content, format string, hooks UserPublication) error {
	if format != "txt" && format != "lrc" {
		return fmt.Errorf("invalid user lyrics format %q", format)
	}
	return s.save(ctx, libraryID, trackID, PriorityUser, content, format, hooks)
}

func (s *Store) save(ctx context.Context, libraryID, trackID string, priority int, content, format string, hooks UserPublication) (err error) {
	unlock, err := s.LockTrack(ctx, libraryID, trackID)
	if err != nil {
		return err
	}
	defer unlock()
	if hooks.Check != nil {
		if err := hooks.Check(); err != nil {
			return err
		}
	}
	libDir := filepath.Join(s.dir, libraryID)
	if err := os.MkdirAll(libDir, 0755); err != nil {
		return fmt.Errorf("create lyrics dir: %w", err)
	}

	base := filepath.Join(libDir, fmt.Sprintf("%s_p%d", trackID, priority))
	tempFilesMu.Lock()
	tmp, err := os.CreateTemp(libDir, ".lyrics-*")
	if err == nil {
		activeTemps[tmp.Name()] = struct{}{}
	}
	tempFilesMu.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(tmp.Name())
		tempFilesMu.Lock()
		delete(activeTemps, tmp.Name())
		tempFilesMu.Unlock()
	}()
	_, writeErr := tmp.WriteString(format + "\n" + content)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if hooks.Register != nil {
		if err := hooks.Register(); err != nil {
			return err
		}
		defer func() {
			if err != nil && hooks.Rollback != nil {
				err = errors.Join(err, hooks.Rollback())
			}
		}()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), base+".lyrics"); err != nil {
		return err
	}
	for _, ext := range []string{".txt", ".lrc"} {
		_ = os.Remove(base + ext)
	}
	return nil
}

// ReadSlot reads a specific source without falling back to another priority.
func (s *Store) ReadSlot(libraryID, trackID string, priority int) (content string, format string, err error) {
	return s.ReadSlotBounded(libraryID, trackID, priority, 0)
}

// ReadSlotBounded limits the content read from disk. A zero limit is unbounded.
func (s *Store) ReadSlotBounded(libraryID, trackID string, priority int, limit int64) (string, string, error) {
	base := filepath.Join(s.dir, libraryID, fmt.Sprintf("%s_p%d", trackID, priority))
	content, format, err := readPublishedFile(base+".lyrics", limit)
	if !os.IsNotExist(err) {
		return content, format, err
	}
	// Compatibility with files written before the single-file format.
	for _, format := range []string{"txt", "lrc"} {
		file, err := os.Open(base + "." + format)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		content, format, err := readContent(file, format, limit)
		file.Close()
		if !os.IsNotExist(err) {
			return content, format, err
		}
	}
	// A writer may have published the single file and then removed the old
	// extensions after our initial open. Retry only the single-file path.
	return readPublishedFile(base+".lyrics", limit)
}

func readPublishedFile(path string, limit int64) (string, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	var header [4]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return "", "", ErrCorruptSlot
		}
		return "", "", err
	}
	if string(header[:]) != "txt\n" && string(header[:]) != "lrc\n" {
		return "", "", ErrCorruptSlot
	}
	content, format, err := readContent(file, string(header[:3]), limit)
	if os.IsNotExist(err) {
		// An explicitly published empty file must not expose stale legacy content.
		return "", "", ErrCorruptSlot
	}
	return content, format, err
}

func readContent(reader io.Reader, format string, limit int64) (string, string, error) {
	if limit > 0 {
		reader = io.LimitReader(reader, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return "", "", err
	}
	if limit > 0 && int64(len(data)) > limit {
		return "", "", ErrTooLarge
	}
	if len(data) == 0 {
		return "", "", os.ErrNotExist
	}
	return string(data), format, nil
}

// CleanStaleTemps runs after writes for this library have finished. Keep
// recent files in case another process is still saving to the same directory.
func (s *Store) CleanStaleTemps(libraryID string, olderThan time.Time) error {
	dir := filepath.Join(s.dir, libraryID)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var cleanupErr error
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".lyrics-") || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().Before(olderThan) {
			path := filepath.Join(dir, entry.Name())
			tempFilesMu.Lock()
			if _, active := activeTemps[path]; !active {
				err = os.Remove(path)
			}
			tempFilesMu.Unlock()
		}
		if err != nil && !os.IsNotExist(err) {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	return cleanupErr
}

// Get returns the highest-priority lyrics whose bit is set in mask.
// actualMask is the bitmask of priorities that actually have files on disk
// (may differ from mask if files were deleted).
func (s *Store) Get(libraryID, trackID string, mask int) (content string, priority int, format string, actualMask int, err error) {
	checkOrder := []int{PriorityUser, PriorityNetwork, PrioritySidecar, PriorityEmbedded}

	for _, prio := range checkOrder {
		if mask&PriorityBit(prio) == 0 {
			continue
		}
		text, slotFormat, readErr := s.ReadSlot(libraryID, trackID, prio)
		if readErr == nil {
			actualMask |= PriorityBit(prio)
			if content == "" {
				content, priority, format = text, prio, slotFormat
			}
		} else if !os.IsNotExist(readErr) {
			// A transient read failure does not mean the source was deleted.
			actualMask |= PriorityBit(prio)
		}
	}
	if content == "" {
		return "", 0, "", 0, fmt.Errorf("no lyrics found")
	}
	return content, priority, format, actualMask, nil
}

func (s *Store) Delete(libraryID, trackID string, priority int) error {
	libDir := filepath.Join(s.dir, libraryID)
	base := filepath.Join(libDir, fmt.Sprintf("%s_p%d", trackID, priority))
	var errs []string
	for _, ext := range []string{".lyrics", ".txt", ".lrc"} {
		if err := os.Remove(base + ext); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("delete lyrics: %s", strings.Join(errs, "; "))
	}
	return nil
}

func (s *Store) DeleteAll(libraryID, trackID string) error {
	libDir := filepath.Join(s.dir, libraryID)
	pattern := filepath.Join(libDir, fmt.Sprintf("%s_p*", trackID))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}
	for _, m := range matches {
		os.Remove(m)
	}
	return nil
}

func detectFormat(content string) string {
	if len(content) == 0 {
		return "txt"
	}
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > 1 && line[0] == '[' {
			closeBracket := strings.IndexByte(line, ']')
			// mm:ss or mm:ss.xxx — up to "[00:16.250]" (11 chars, ']' at 10).
			if closeBracket > 1 && closeBracket <= 10 {
				timePart := line[1:closeBracket]
				if strings.Contains(timePart, ":") {
					return "lrc"
				}
			}
		}
	}
	return "txt"
}
