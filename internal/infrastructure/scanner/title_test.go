package scanner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/metadata"
)

func TestOverwriteTitleIsCleanedBeforeWrite(t *testing.T) {
	artist := strings.Repeat("A", 100)
	song := strings.Repeat("S", 160)
	meta := &metadata.AudioMeta{Title: artist + " - " + song}
	artists := []*domain.TrackArtist{{Role: "performer", Artist: &domain.Artist{Name: artist}}}
	track := &domain.Track{Title: "Old title"}
	assert.True(t, refreshTrackTitle(track, meta, nil, true, false, artists))
	assert.Equal(t, song, track.Title)
	assert.Equal(t, domain.TitleSourceEmbedded, track.TitleSource)
	assert.False(t, refreshTrackTitle(track, meta, nil, true, false, artists))
}

func TestRefreshTrackTitle(t *testing.T) {
	meta := &metadata.AudioMeta{Title: "Artist - Song", Artist: "Artist"}
	track := &domain.Track{Title: meta.Title}
	assert.True(t, refreshTrackTitle(track, meta, nil, true, false, nil))
	assert.Equal(t, "Song", track.Title)
	assert.Equal(t, domain.TitleSourceEmbedded, track.TitleSource)
	assert.False(t, refreshTrackTitle(track, meta, nil, true, false, nil))

	meta.TitleFromFilename = true
	assert.True(t, refreshTrackTitle(track, meta, &metadata.EnrichmentResult{}, true, false, nil))
	assert.Equal(t, domain.TitleSourceFilename, track.TitleSource)

	assert.True(t, refreshTrackTitle(track, meta, &metadata.EnrichmentResult{Title: "Network title"}, true, false, nil))
	assert.Equal(t, "Network title", track.Title)
	assert.Equal(t, domain.TitleSourceNetwork, track.TitleSource)
	assert.False(t, refreshTrackTitle(track, meta, nil, false, false, nil))
	assert.False(t, refreshTrackTitle(track, meta, nil, true, true, nil))
	assert.Equal(t, "Network title", track.Title)
}

func TestScanRetainsConfirmedTitleWithoutUserCandidate(t *testing.T) {
	meta := &metadata.AudioMeta{Title: "Artist - Song", Artist: "Artist", TitleFromFilename: true}
	network := &metadata.EnrichmentResult{Title: "Platform title"}
	track := &domain.Track{Title: "Confirmed", TitleSource: domain.TitleSourceUser}
	for _, overwrite := range []bool{false, true} {
		assert.False(t, refreshTrackTitle(track, meta, network, overwrite, false, nil))
		assert.False(t, refreshTrackTitle(track, meta, nil, overwrite, false, nil))
	}
	title, source := selectChangedTrackTitle(track, meta, network, false, nil, "")
	assert.Equal(t, "Confirmed", title)
	assert.Equal(t, domain.TitleSourceUser, source)
	track.Title, track.TitleSource = "Old platform title", domain.TitleSourceNetwork
	title, source = selectChangedTrackTitle(track, meta, nil, true, nil, "")
	assert.Equal(t, "Old platform title", title)
	assert.Equal(t, domain.TitleSourceNetwork, source)
	assert.True(t, refreshTrackTitle(track, meta, &metadata.EnrichmentResult{Title: "New confirmation", TitleFromUser: true}, false, false, nil))
	assert.Equal(t, "New confirmation", track.Title)
}

func TestScannedTrackTitleKeepsUserProvenance(t *testing.T) {
	meta := &metadata.AudioMeta{Title: "Artist - Song", Artist: "Artist"}
	enrichment := &metadata.EnrichmentResult{Source: "musicbrainz", Title: meta.Title, TitleFromUser: true}
	title, source := SelectTrackTitle(meta, enrichment, nil)
	assert.Equal(t, "Artist - Song", title)
	assert.Equal(t, domain.TitleSourceUser, source)
}

func TestScannedTrackTitle(t *testing.T) {
	performer := &domain.TrackArtist{Role: "performer", Artist: &domain.Artist{Name: "凤凰传奇"}}
	albumArtist := &domain.TrackArtist{Role: "album_artist", Artist: &domain.Artist{Name: "凤凰传奇"}}
	for _, tt := range []struct {
		name, title, artist, album, resolvedAlbum, enrichedTitle, want string
		filename                                                       bool
		artists                                                        []*domain.TrackArtist
	}{
		{name: "embedded performer prefix", title: "凤凰传奇 - 最后的讨伐", artist: "凤凰传奇", want: "最后的讨伐"},
		{name: "filename performer suffix with copy numbers", title: "全是爱 - 凤凰传奇 (1)（2）", filename: true, artists: []*domain.TrackArtist{performer}, want: "全是爱"},
		{name: "no performer", title: "全是爱 - 凤凰传奇 (1)", filename: true, artists: []*domain.TrackArtist{albumArtist}, want: "全是爱 - 凤凰传奇 (1)"},
		{name: "network or user title takes precedence", title: "凤凰传奇 - 歌曲", artist: "凤凰传奇", enrichedTitle: "凤凰传奇 - Live", want: "凤凰传奇 - Live"},
		{name: "selected title equals original", title: "凤凰传奇 - Live", artist: "凤凰传奇", enrichedTitle: "凤凰传奇 - Live", want: "凤凰传奇 - Live"},
		{name: "longest album suffix", title: "Song - Album - Deluxe Edition", album: "Album - Deluxe Edition", resolvedAlbum: "Deluxe Edition", filename: true, want: "Song"},
		{name: "raw tag differs from resolved album", title: "Song - AC/DC", album: "AC/DC", resolvedAlbum: "AC DC", want: "Song"},
		{name: "internal segment", title: "Part One - 凤凰传奇 - Part Two", artist: "凤凰传奇", want: "Part One - 凤凰传奇 - Part Two"},
		{name: "number in song title", title: "凤凰传奇 - 全是爱 (1)", artist: "凤凰传奇", filename: true, want: "全是爱 (1)"},
		{name: "preserve non-filename brackets", title: "全是爱 - 凤凰传奇 (1)", artist: "凤凰传奇", want: "全是爱 - 凤凰传奇 (1)"},
		{name: "nothing left after matching", title: "凤凰传奇 - Album (1)", artist: "凤凰传奇", album: "Album", filename: true, want: "凤凰传奇 - Album (1)"},
		{name: "separator shares a boundary space", title: "Artist - - Song", artist: "Artist -", want: "Song"},
		{name: "copy number after numbered album name", title: "Song - Album (1) (2)", album: "Album (1)", filename: true, want: "Song"},
		{name: "copy numbers do not count toward name length", title: "The Band - Live - EP (1) (2)", artist: "The Band - Live", album: "Live - EP", filename: true, want: "EP (1) (2)"},
		{name: "adjacent separators leave no song title", title: "Artist -  - Album", artist: "Artist", album: "Album", want: "Artist -  - Album"},
		{name: "remaining numbered album is not a song title", title: "Artist - Album (1) (2)", artist: "Artist", album: "Album (1)", filename: true, want: "Artist - Album (1) (2)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meta := &metadata.AudioMeta{Title: tt.title, Artist: tt.artist, Album: tt.album, TitleFromFilename: tt.filename}
			var enrichment *metadata.EnrichmentResult
			if tt.enrichedTitle != "" {
				enrichment = &metadata.EnrichmentResult{Title: tt.enrichedTitle}
			}
			title, source := SelectTrackTitle(meta, enrichment, tt.artists, tt.resolvedAlbum)
			assert.Equal(t, tt.want, title)
			if enrichment != nil {
				assert.Equal(t, domain.TitleSourceNetwork, source)
			} else {
				assert.Equal(t, meta.TitleSource(), source)
			}
		})
	}
}
