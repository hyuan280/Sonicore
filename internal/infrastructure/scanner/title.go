package scanner

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/metadata"
)

const titleSeparator = " - "

var filenameCopySuffix = regexp.MustCompile(`^(?:\s*(?:\([0-9]+\)|（[0-9]+）))+$`)

// SelectTrackTitle preserves the scanner's title priority. Only a title
// selected from the current file is eligible for cleanup.
func SelectTrackTitle(meta *metadata.AudioMeta, enrichment *metadata.EnrichmentResult, trackArtists []*domain.TrackArtist, albumTitles ...string) (string, domain.TitleSource) {
	if enrichment != nil && enrichment.Title != "" {
		return enrichment.Title, enrichment.TitleSource()
	}
	source := meta.TitleSource()
	return cleanLocalTitle(meta, source, trackArtists, albumTitles...), source
}

func refreshTrackTitle(track *domain.Track, meta *metadata.AudioMeta, enrichment *metadata.EnrichmentResult, overwrite, identifyFailed bool, artists []*domain.TrackArtist, albumTitles ...string) bool {
	title, source := track.Title, track.TitleSource
	switch {
	case enrichment != nil && enrichment.TitleFromUser && enrichment.Title != "":
		title, source = enrichment.Title, domain.TitleSourceUser
	case source == domain.TitleSourceUser || identifyFailed:
		return false
	case enrichment != nil && enrichment.Title != "" && (title == "" || meta.TitleFromFilename || overwrite):
		title, source = enrichment.Title, enrichment.TitleSource()
	case overwrite && !identifyFailed && meta.Title != "":
		title, source = SelectTrackTitle(meta, nil, artists, albumTitles...)
	case source.IsLocal():
		if cleaned := cleanLocalTitle(meta, source, artists, albumTitles...); cleaned != meta.Title {
			title = cleaned
		}
	}
	if title == track.Title && source == track.TitleSource {
		return false
	}
	track.Title, track.TitleSource = title, source
	return true
}

func selectChangedTrackTitle(previous *domain.Track, meta *metadata.AudioMeta, enrichment *metadata.EnrichmentResult, identifyFailed bool, artists []*domain.TrackArtist, album string) (string, domain.TitleSource) {
	if enrichment != nil && enrichment.TitleFromUser && enrichment.Title != "" {
		return enrichment.Title, domain.TitleSourceUser
	}
	if previous != nil && (identifyFailed || previous.TitleSource == domain.TitleSourceUser) {
		return previous.Title, previous.TitleSource
	}
	return SelectTrackTitle(meta, enrichment, artists, album)
}

func cleanLocalTitle(meta *metadata.AudioMeta, source domain.TitleSource, trackArtists []*domain.TrackArtist, albumTitles ...string) string {
	title := meta.Title
	if !source.IsLocal() || !strings.Contains(title, titleSeparator) {
		return title
	}

	names := []string{meta.Artist, meta.Album}
	names = append(names, albumTitles...)
	names = append(names, meta.Artists...)
	for _, artist := range trackArtists {
		if artist.Role == "performer" && artist.Artist != nil {
			names = append(names, artist.Artist.Name)
		}
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "", "unknown", "unknown artist", "unknown album":
			return true
		}
		return false
	})
	original := title
	for allowCopySuffix := source == domain.TitleSourceFilename; ; {
		left, right := titleEdgeMatches(title, names, allowCopySuffix)
		if left.nameLength == 0 && right.nameLength == 0 {
			if title == original {
				return original
			}
			return strings.TrimSpace(title)
		}
		if left.nameLength >= right.nameLength {
			title = title[left.cut:]
		} else {
			title = title[:right.cut]
			allowCopySuffix = false
		}
		remaining := strings.TrimSpace(title)
		if remaining == "" || slices.ContainsFunc(names, func(name string) bool {
			return matchesTitleName(remaining, strings.TrimSpace(name), allowCopySuffix)
		}) {
			return original
		}
	}
}

type titleEdgeMatch struct {
	cut        int // byte offset of the slice boundary
	nameLength int // name length in runes, excluding separators and copy numbers
}

func matchesTitleName(segment, name string, allowCopySuffix bool) bool {
	if strings.EqualFold(segment, name) {
		return true
	}
	if !allowCopySuffix {
		return false
	}
	// Compare the full name before checking copy numbers, including any
	// numeric parentheses that are part of the name itself.
	runes := utf8.RuneCountInString(name)
	for offset := range segment {
		if runes == 0 {
			return strings.EqualFold(segment[:offset], name) && filenameCopySuffix.MatchString(segment[offset:])
		}
		runes--
	}
	return false
}

// Try every separator boundary so a name can span several segments. For a
// filename, the terminal copy suffix may be ignored when comparing its edge.
func titleEdgeMatches(title string, names []string, allowCopySuffix bool) (left, right titleEdgeMatch) {
	for offset := 0; offset < len(title); {
		index := strings.Index(title[offset:], titleSeparator)
		if index < 0 {
			break
		}
		index += offset
		end := index + len(titleSeparator)
		prefix, suffix := strings.TrimSpace(title[:index]), strings.TrimSpace(title[end:])
		for _, name := range names {
			name = strings.TrimSpace(name)
			length := utf8.RuneCountInString(name)
			if length > left.nameLength && strings.EqualFold(prefix, name) {
				left = titleEdgeMatch{cut: end, nameLength: length}
			}
			if length > right.nameLength && matchesTitleName(suffix, name, allowCopySuffix) {
				right = titleEdgeMatch{cut: index, nameLength: length}
			}
		}
		// Adjacent separators can share their boundary space.
		offset = index + 1
	}
	return left, right
}
