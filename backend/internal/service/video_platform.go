package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

func (s *OpenAIGatewayService) BoundVideoAccountPlatform(ctx context.Context, id int64) (string, error) {
	a, err := s.accountRepo.GetByID(ctx, id)
	if err != nil {
		return "", err
	}
	if a == nil {
		return "", fmt.Errorf("video account not found")
	}
	return a.Platform, nil
}

const (
	PlatformSeedance = domain.PlatformSeedance
	PlatformWan      = domain.PlatformWan
	PlatformKling    = domain.PlatformKling
	PlatformSora     = domain.PlatformSora

	VideoAPIModeCredential  = "video_api_mode"
	VideoAPIPathCredential  = "video_api_path"
	VideoAPIModeNative      = "native"
	VideoAPIModePassthrough = "passthrough"
	VideoAPIModeCustom      = "custom"
)

func IsVideoPlatform(platform string) bool { return domain.IsVideoPlatform(platform) }

func supportsReferenceVideoPricing(platform string) bool {
	return IsVideoPlatform(platform) || platform == PlatformGrok || platform == PlatformComposite || platform == PlatformOpenAI
}

func IsProviderVideoTask(key string) bool {
	for _, prefix := range []string{"seedance:", "wan:", "kling:", "sora:"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func videoUsageDuration(result *OpenAIForwardResult) int {
	if IsProviderVideoTask(result.ResponseID) {
		return result.VideoDurationSeconds
	}
	return NormalizeVideoBillingDurationSecondsOrDefault(result.VideoDurationSeconds)
}

func lookupProviderVideoResolution(resolution string) (string, bool) {
	value := strings.ToLower(strings.TrimSpace(resolution))
	switch value {
	case "540p", "768p", "1024p", "1440p", "2160p":
		return value, true
	}
	return LookupVideoBillingResolution(value)
}

func videoTaskResolution(taskKey, resolution string) string {
	if IsProviderVideoTask(taskKey) {
		if normalized, ok := lookupProviderVideoResolution(resolution); ok {
			return normalized
		}
		return strings.TrimSpace(resolution)
	}
	return NormalizeVideoBillingResolutionOrDefault(resolution)
}
func VideoPlatformModels(platform string) []string { return domain.VideoPlatformModels(platform) }

func ValidateVideoAccount(platform, accountType string, credentials map[string]any) error {
	if err := validateVideoModelRoutes(platform, credentials); err != nil {
		return err
	}
	if !IsVideoPlatform(platform) {
		return nil
	}
	if accountType != AccountTypeAPIKey {
		return fmt.Errorf("%s accounts only support apikey credentials", platform)
	}
	a := &Account{Credentials: credentials}
	if raw, exists := credentials[VideoAPIModeCredential]; exists {
		if _, valid := raw.(string); !valid {
			return fmt.Errorf("video API mode must be a string")
		}
	}
	mode := a.VideoAPIMode()
	if mode != VideoAPIModeNative && !a.UsesVideoAPIPassthrough() {
		return fmt.Errorf("invalid video API mode: %s", mode)
	}
	if a.UsesVideoAPIPassthrough() {
		if strings.TrimSpace(a.GetCredential("api_key")) == "" {
			return fmt.Errorf("%s passthrough mode requires an API key", platform)
		}
		if mode == VideoAPIModeCustom {
			_, err := a.customVideoAPIPath()
			return err
		}
		return nil
	}
	if platform == PlatformKling && (a.GetCredential("kling_access_key") != "" || a.GetCredential("kling_secret_key") != "") {
		if strings.TrimSpace(a.GetCredential("kling_access_key")) == "" || strings.TrimSpace(a.GetCredential("kling_secret_key")) == "" {
			return fmt.Errorf("kling requires both access key and secret key")
		}
		return nil
	}
	if strings.TrimSpace(a.GetCredential("api_key")) == "" {
		return fmt.Errorf("%s requires an API key", platform)
	}
	return nil
}

func (a *Account) VideoAPIMode() string {
	mode := strings.TrimSpace(a.GetCredential(VideoAPIModeCredential))
	if mode == "" {
		return VideoAPIModeNative
	}
	return mode
}

func (a *Account) UsesVideoAPIPassthrough() bool {
	mode := a.VideoAPIMode()
	return mode == VideoAPIModePassthrough || mode == VideoAPIModeCustom
}

func (a *Account) customVideoAPIPath() (string, error) {
	raw, _ := a.Credentials[VideoAPIPathCredential].(string)
	return validateCustomVideoAPIPath(raw)
}

func validateCustomVideoAPIPath(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	// Leave room for the provider, account, and upstream task ID in the public ID.
	collection := strings.TrimSuffix(path, "/")
	if clean, ok := sanitizedUpstreamPathSuffix(collection); ok && clean != "" && clean == collection && len(path) <= 512 {
		return path, nil
	}
	return "", fmt.Errorf("invalid video API path: enter a path such as /v2/videos")
}

func videoAccountBaseURL(a *Account) string {
	if base := strings.TrimSpace(a.GetCredential("base_url")); base != "" {
		return base
	}
	return domain.VideoPlatformBaseURL(a.Platform)
}
