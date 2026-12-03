package scanner

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sonicore/server/internal/core/domain"
	"github.com/sonicore/server/internal/infrastructure/metadata"
)

func TestApplyTrackIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, oldSource, oldID, embeddedID, wantSource, wantID string
		enrichment                                             *metadata.EnrichmentResult
		overwrite, identifyFailed, changed                     bool
		wantMBAlias                                            string
	}{
		{
			name: "missing scan fills ID and source together", oldSource: "user",
			enrichment: &metadata.EnrichmentResult{Source: "netease", TrackExternalID: "123"},
			wantSource: "netease", wantID: "123", changed: true,
		},
		{
			name: "missing scan keeps existing pair", oldSource: "musicbrainz", oldID: "old",
			enrichment: &metadata.EnrichmentResult{Source: "netease", TrackExternalID: "123"},
			wantSource: "musicbrainz", wantID: "old",
		},
		{
			name: "overwrite repairs a mislabeled ID", oldSource: "user", oldID: "123", overwrite: true,
			enrichment: &metadata.EnrichmentResult{Source: "netease", TrackExternalID: "123"},
			wantSource: "netease", wantID: "123", changed: true,
		},
		{
			name: "overwrite without an ID keeps existing pair", oldSource: "user", oldID: "123", overwrite: true,
			enrichment: &metadata.EnrichmentResult{Source: "netease"}, wantSource: "user", wantID: "123",
		},
		{
			name: "embedded ID has MusicBrainz source", oldSource: "user", embeddedID: "mbid",
			wantSource: "musicbrainz", wantID: "mbid", changed: true,
		},
		{
			name: "embedded MBID wins over MusicBrainz text result", oldSource: "user", embeddedID: "mbid",
			enrichment: &metadata.EnrichmentResult{Source: "musicbrainz", TrackExternalID: "text-match"},
			wantSource: "musicbrainz", wantID: "mbid", changed: true,
		},
		{
			name: "NetEase fill retains embedded MBID as alias", oldSource: "musicbrainz", embeddedID: "mbid",
			enrichment: &metadata.EnrichmentResult{Source: "netease", TrackExternalID: "123"},
			wantSource: "netease", wantID: "123", wantMBAlias: "mbid", changed: true,
		},
		{
			name: "overwrite backfills alias even when primary pair is unchanged", oldSource: "netease", oldID: "123", embeddedID: "mbid", overwrite: true,
			enrichment: &metadata.EnrichmentResult{Source: "netease", TrackExternalID: "123"},
			wantSource: "netease", wantID: "123", wantMBAlias: "mbid", changed: true,
		},
		{
			name: "identify error keeps existing identity despite embedded MBID", oldSource: "netease", oldID: "confirmed", embeddedID: "mbid",
			overwrite: true, identifyFailed: true, wantSource: "netease", wantID: "confirmed",
		},
		{
			name: "clean miss still allows embedded fallback", oldSource: "netease", oldID: "old", embeddedID: "mbid",
			overwrite: true, wantSource: "musicbrainz", wantID: "mbid", wantMBAlias: "mbid", changed: true,
		},
		{
			name: "explicit user correction still wins", oldSource: "musicbrainz", oldID: "old", embeddedID: "mbid",
			enrichment: &metadata.EnrichmentResult{Source: "netease", TrackExternalID: "456", UserTrackID: true},
			wantSource: "netease", wantID: "456", wantMBAlias: "old", changed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			track := &domain.Track{MetadataSource: tc.oldSource, ExternalID: tc.oldID}
			meta := &metadata.AudioMeta{MBID: tc.embeddedID}
			assert.Equal(t, tc.changed, applyTrackIdentity(track, meta, tc.enrichment, tc.overwrite, tc.identifyFailed))
			assert.Equal(t, tc.wantSource, track.MetadataSource)
			assert.Equal(t, tc.wantID, track.ExternalID)
			assert.Equal(t, tc.wantMBAlias, track.ExternalIDs["musicbrainz"])
		})
	}
}
