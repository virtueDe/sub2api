//go:build unit

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLoadImageStorageFromEnv guards against a viper trap that silently disabled
// asynchronous image tasks for every environment-variable-only deployment.
//
// viper only decodes keys returned by AllKeys(), which unions SetDefault keys,
// config-file keys and explicit BindEnv keys. AutomaticEnv can override a key
// that is already in that list, but it never introduces a new one. Credentials
// such as image_storage.bucket therefore need an (empty) default registered, or
// IMAGE_STORAGE_BUCKET is dropped on the floor and Active() stays false while
// image_storage.enabled reads true — the endpoints 404 with no useful signal.
func TestLoadImageStorageFromEnv(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_ENDPOINT", "https://acct.r2.cloudflarestorage.com")
	t.Setenv("IMAGE_STORAGE_BUCKET", "my-images")
	t.Setenv("IMAGE_STORAGE_ACCESS_KEY_ID", "ak")
	t.Setenv("IMAGE_STORAGE_SECRET_ACCESS_KEY", "sk")
	t.Setenv("IMAGE_STORAGE_PUBLIC_BASE_URL", "https://cdn.example.com")

	cfg, err := Load()
	require.NoError(t, err)

	require.True(t, cfg.ImageStorage.Enabled)
	require.Equal(t, "https://acct.r2.cloudflarestorage.com", cfg.ImageStorage.Endpoint)
	require.Equal(t, "my-images", cfg.ImageStorage.Bucket)
	require.Equal(t, "ak", cfg.ImageStorage.AccessKeyID)
	require.Equal(t, "sk", cfg.ImageStorage.SecretAccessKey)
	require.Equal(t, "https://cdn.example.com", cfg.ImageStorage.PublicBaseURL)

	require.True(t, cfg.ImageStorage.IsConfigured())
	require.True(t, cfg.ImageStorage.Active(), "async image tasks must be active when every credential is supplied via env")
}

func TestImageStorageLocalEnv(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("IMAGE_STORAGE_BACKEND", "local")
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_LOCAL_PUBLIC_BASE_URL", "https://direct.test")
	t.Setenv("IMAGE_STORAGE_LOCAL_MAX_SIZE_GB", "30")
	t.Setenv("IMAGE_STORAGE_LOCAL_RETENTION_HOURS", "8")
	t.Setenv("IMAGE_STORAGE_LOCAL_CLEANUP_INTERVAL_HOURS", "3")
	t.Setenv("IMAGE_STORAGE_LOCAL_ALERT_THRESHOLD_GB", "4")
	t.Setenv("IMAGE_STORAGE_LOCAL_DIRECTORY", "/app/data/images-local")
	cfg, err := Load()
	require.NoError(t, err)
	require.True(t, cfg.ImageStorage.Active())
	require.Equal(t, "local", cfg.ImageStorage.Backend)
	require.Equal(t, "/app/data/images-local", cfg.ImageStorage.LocalDirectory)
	require.Equal(t, 30, cfg.ImageStorage.LocalMaxSizeGB)
	require.Equal(t, 8, cfg.ImageStorage.LocalRetentionHours)
	require.Equal(t, 3, cfg.ImageStorage.LocalCleanupIntervalHours)
	require.Equal(t, 4, cfg.ImageStorage.LocalAlertThresholdGB)
}

func TestImageTaskResultsPrivateConfig(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("IMAGE_TASK_RESULTS_WRITE_PERCENT", "5")
	t.Setenv("IMAGE_TASK_RESULTS_ENDPOINT", "https://storage.test")
	t.Setenv("IMAGE_TASK_RESULTS_BUCKET", "private-results")
	t.Setenv("IMAGE_TASK_RESULTS_ACCESS_KEY_ID", "test-id")
	t.Setenv("IMAGE_TASK_RESULTS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("IMAGE_TASK_RESULTS_FORCE_PATH_STYLE", "true")
	cfg, err := Load()
	require.NoError(t, err)
	c := cfg.ImageTaskResults
	require.Equal(t, 5, c.WritePercent)
	require.Equal(t, "private-results", c.Bucket)
	require.True(t, c.ForcePathStyle)
	require.Error(t, c.Validate(c.Bucket))
	c.WritePercent = 101
	require.Error(t, c.Validate(""))
	c.WritePercent = 0
	require.NoError(t, c.Validate(""))
	c.Endpoint = "http://storage.test"
	require.Error(t, c.Validate(""))
	require.Error(t, (ImageTaskResultConfig{WritePercent: 1}).Validate(""))
	require.NoError(t, (ImageTaskResultConfig{}).Validate(""))
}
