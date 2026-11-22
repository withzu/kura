package kura

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const (
	bundleExt  = ".bundle"
	metaFinger = "Kura-Fingerprint"
	partSize   = 16 << 20
)

type Store struct {
	c      *minio.Client
	bucket string
	prefix string
}

func newStore(ctx context.Context, cfg S3Config) (*Store, error) {
	creds := credentials.NewIAM("")
	if cfg.AccessKey != "" {
		creds = credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, "")
	}
	lookup := minio.BucketLookupAuto
	if cfg.PathStyle {
		lookup = minio.BucketLookupPath
	}
	c, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:        creds,
		Secure:       cfg.Secure,
		Region:       cfg.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, err
	}
	ok, err := c.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("s3: cannot access bucket %q: %w", cfg.Bucket, err)
	}
	if !ok {
		if !cfg.CreateBucket {
			return nil, fmt.Errorf("s3: bucket %q does not exist (set KURA_S3_CREATE_BUCKET=true to create it)", cfg.Bucket)
		}
		if err := c.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: cfg.Region}); err != nil {
			return nil, fmt.Errorf("s3: create bucket %q: %w", cfg.Bucket, err)
		}
	}
	return &Store{c: c, bucket: cfg.Bucket, prefix: cfg.Prefix}, nil
}

func (s *Store) dir(repo Repo) string {
	if s.prefix == "" {
		return repo.Name + "/"
	}
	return s.prefix + "/" + repo.Name + "/"
}

func (s *Store) snapshots(ctx context.Context, repo Repo) ([]string, error) {
	var keys []string
	for obj := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: s.dir(repo)}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		if strings.HasSuffix(obj.Key, bundleExt) && !strings.Contains(strings.TrimPrefix(obj.Key, s.dir(repo)), "/") {
			keys = append(keys, obj.Key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

func (s *Store) fingerprint(ctx context.Context, key string) (string, error) {
	info, err := s.c.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return "", err
	}
	for k, v := range info.UserMetadata {
		if strings.EqualFold(k, metaFinger) {
			return v, nil
		}
	}
	return "", nil
}

func (s *Store) put(ctx context.Context, key string, r io.Reader, fingerprint string) (int64, error) {
	info, err := s.c.PutObject(ctx, s.bucket, key, r, -1, minio.PutObjectOptions{
		ContentType:  "application/x-git-bundle",
		UserMetadata: map[string]string{metaFinger: fingerprint},
		PartSize:     partSize,
		NumThreads:   1,
	})
	return info.Size, err
}

func (s *Store) remove(ctx context.Context, key string) error {
	return s.c.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}
