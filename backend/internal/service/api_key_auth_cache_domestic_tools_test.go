package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthSnapshotDomesticToolConfigRoundtrip(t *testing.T) {
	groupID := int64(41)
	zeroPrice := 0.0
	apiKey := &APIKey{
		ID: 51, UserID: 61, GroupID: &groupID, Status: StatusActive,
		User: &User{ID: 61, Status: StatusActive},
		Group: &Group{
			ID: groupID, Name: "tools", Platform: PlatformKimi, Status: StatusActive,
			DomesticToolConfig: domain.DomesticToolConfig{
				domain.DomesticToolTTS: {Path: "/speech/synthesize", Price: &zeroPrice},
				domain.DomesticToolOCR: {Path: "/document/ocr"},
			},
		},
	}
	svc := &APIKeyService{}
	payload, err := json.Marshal(APIKeyAuthCacheEntry{Snapshot: svc.snapshotFromAPIKey(context.Background(), apiKey)})
	require.NoError(t, err)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &cached))

	materialized, used, err := svc.applyAuthCacheEntry(apiKey.Key, &cached)
	require.NoError(t, err)
	require.True(t, used)
	require.Equal(t, apiKey.Group.DomesticToolConfig, materialized.Group.DomesticToolConfig)
}
