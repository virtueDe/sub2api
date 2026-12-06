//go:build unit

package service

import (
	"context"
	"math"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestAdminServiceGroupDomesticToolConfig(t *testing.T) {
	ctx := context.Background()
	zero := 0.0
	config := domain.DomesticToolConfig{
		domain.DomesticToolSearch: {Price: &zero},
		domain.DomesticToolOCR:    {Path: "/api/paas/v4/ocr"},
	}
	for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			repo := &groupRepoStubForAdmin{createID: 51}
			svc := &adminServiceImpl{groupRepo: repo}
			group, err := svc.CreateGroup(ctx, &CreateGroupInput{
				Name:               "tools-" + platform,
				Platform:           platform,
				RateMultiplier:     1,
				DomesticToolConfig: config,
			})
			require.NoError(t, err)
			require.Equal(t, config, repo.created.DomesticToolConfig)

			repo.getByID = group
			_, err = svc.UpdateGroup(ctx, group.ID, &UpdateGroupInput{Name: "renamed"})
			require.NoError(t, err)
			require.Equal(t, config, repo.updated.DomesticToolConfig)

			emptyConfig := domain.DomesticToolConfig{}
			_, err = svc.UpdateGroup(ctx, group.ID, &UpdateGroupInput{DomesticToolConfig: &emptyConfig})
			require.NoError(t, err)
			require.Equal(t, emptyConfig, repo.updated.DomesticToolConfig)

			_, err = svc.UpdateGroup(ctx, group.ID, &UpdateGroupInput{DomesticToolConfig: &config})
			require.NoError(t, err)
			_, err = svc.UpdateGroup(ctx, group.ID, &UpdateGroupInput{Platform: PlatformOpenAI})
			require.NoError(t, err)
			require.Equal(t, emptyConfig, repo.updated.DomesticToolConfig)
		})
	}
}

func TestAdminServiceRejectsInvalidDomesticToolConfig(t *testing.T) {
	negative := -0.5
	invalid := math.Inf(1)
	for _, cfg := range []domain.DomesticToolConfig{
		{"unrecognized": {}},
		{domain.DomesticToolTTS: {Price: &negative}},
		{domain.DomesticToolASR: {Price: &invalid}},
		{domain.DomesticToolFetch: {Path: "//example.com/tools"}},
		{domain.DomesticToolFetch: {Path: "/v1/../tools"}},
		{domain.DomesticToolFetch: {Path: "/v1/%2e%2e/tools"}},
		{domain.DomesticToolFetch: {Path: "/v1/tools?override=true"}},
		{domain.DomesticToolFetch: {Path: "/v1/tools#fragment"}},
		{domain.DomesticToolFetch: {Path: "/v1/\\tools"}},
		{domain.DomesticToolFetch: {Path: "/v1/\r\ntools"}},
	} {
		_, err := normalizeGroupDomesticToolConfig(PlatformKimi, cfg)
		require.Equal(t, "INVALID_DOMESTIC_TOOL_CONFIG", infraerrors.Reason(err), "%+v", cfg)
	}
}
