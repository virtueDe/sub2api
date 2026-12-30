package repository

import (
	"bytes"
	"context"
	"io"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// This bucket has its own credentials and lifecycle. Never generate download
// URLs for task JSON or resolve it through the user-facing image backend.
type privateImageTaskResults struct {
	client *s3.Client
	bucket string
}

func ProvideImageTaskResultStore(cfg *config.Config) (service.ImageTaskResultStore, error) {
	c := cfg.ImageTaskResults
	if err := c.Validate(cfg.ImageStorage.Bucket); err != nil {
		return nil, err
	}
	if c.Bucket == "" {
		return nil, nil
	}
	client, err := newS3Client(context.Background(), s3ClientParams{
		Endpoint: c.Endpoint, Region: c.Region, ForcePathStyle: c.ForcePathStyle,
		AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey,
	})
	if err != nil {
		return nil, err
	}
	return &privateImageTaskResults{client: client, bucket: c.Bucket}, nil
}

func (s *privateImageTaskResults) Put(ctx context.Context, key string, data []byte) error {
	contentType := "application/json"
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, ContentType: &contentType, Body: bytes.NewReader(data),
	})
	return err
}

func (s *privateImageTaskResults) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	res, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}
