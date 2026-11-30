package service

import (
	"context"
	"mime"
	"net/http"
	"strings"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	// StudioSDJGroupID is the SDJ group backed by Mai Token.
	StudioSDJGroupID         = 64
	StudioVideoAssetMaxBytes = 64 << 20
)

func (s *OpenAIGatewayService) StoreStudioVideoAsset(ctx context.Context, data []byte, declaredType string) (string, error) {
	contentType, extension := studioVideoAssetType(data, declaredType)
	if extension == "" {
		return "", apperrors.New(http.StatusUnsupportedMediaType, "STUDIO_VIDEO_ASSET_TYPE", "素材格式不受支持或文件为空")
	}
	if len(data) > StudioVideoAssetMaxBytes || (strings.HasPrefix(contentType, "image/") && len(data) > 20<<20) {
		return "", apperrors.New(http.StatusRequestEntityTooLarge, "STUDIO_VIDEO_ASSET_SIZE", "素材文件超出大小限制")
	}
	uploader := s.mediaResultUploader()
	if uploader == nil || uploader.storage == nil {
		return "", apperrors.ServiceUnavailable("STUDIO_VIDEO_ASSET_STORAGE", "视频素材存储未配置或暂不可用")
	}

	objectKey := uploader.prefix + "studio-video-assets/" + uuid.NewString() + extension
	link, err := uploader.storage.Save(ctx, objectKey, contentType, data)
	if err != nil {
		logger.FromContext(ctx).Warn("studio_video_asset.save_failed", zap.Error(err))
		return "", apperrors.ServiceUnavailable("STUDIO_VIDEO_ASSET_STORAGE", "视频素材保存失败")
	}
	if err := validateMediaDownloadURL(link); err != nil {
		return "", apperrors.ServiceUnavailable("STUDIO_VIDEO_ASSET_URL", "视频素材存储需要可从公网访问的地址")
	}
	return link, nil
}

func studioVideoAssetType(data []byte, declaredType string) (contentType, extension string) {
	switch http.DetectContentType(data) {
	case "image/png":
		return "image/png", ".png"
	case "image/jpeg":
		return "image/jpeg", ".jpg"
	case "image/gif":
		return "image/gif", ".gif"
	case "image/webp":
		return "image/webp", ".webp"
	case "audio/mpeg":
		return "audio/mpeg", ".mp3"
	case "audio/wave":
		return "audio/wav", ".wav"
	}
	declared, _, _ := mime.ParseMediaType(declaredType)
	// MPEG Layer III frames can occur without an ID3 tag.
	if len(data) >= 4 && data[0] == 0xff && data[1]&0xe6 == 0xe2 && data[1]&0x18 != 0x08 &&
		data[2]&0xf0 != 0xf0 && data[2]&0x0c != 0x0c {
		return "audio/mpeg", ".mp3"
	}
	contentType, extension, _ = generatedVideoType(data, "")
	if contentType == "video/mp4" && (declared == "audio/mp4" || string(data[8:12]) == "M4A ") {
		return "audio/mp4", ".m4a"
	}
	switch contentType {
	case "video/mp4", "video/quicktime", "video/webm":
		return contentType, extension
	}
	return "", ""
}
