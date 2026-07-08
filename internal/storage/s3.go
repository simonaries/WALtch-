package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// S3Storage stores objects on an S3-compatible backend.
type S3Storage struct {
	client  *s3.Client
	bucket  string
	cryptor *Cryptor
}

// S3Options configures an S3Storage.
type S3Options struct {
	Bucket       string
	Region       string
	Endpoint     string
	AccessKey    string
	SecretKey    string
	UsePathStyle bool
}

// NewS3Storage constructs an S3Storage from options.
func NewS3Storage(ctx context.Context, opts S3Options, cryptor *Cryptor) (*S3Storage, error) {
	if opts.Bucket == "" {
		return nil, fmt.Errorf("s3 bucket is required")
	}
	region := opts.Region
	if region == "" {
		region = "us-east-1"
	}
	loadOpts := []func(*awscfg.LoadOptions) error{
		awscfg.WithRegion(region),
	}
	if opts.AccessKey != "" && opts.SecretKey != "" {
		loadOpts = append(loadOpts, awscfg.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(opts.AccessKey, opts.SecretKey, "")))
	}
	cfg, err := awscfg.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	clientOpts := []func(*s3.Options){
		func(o *s3.Options) {
			o.Region = region
		},
	}
	if opts.Endpoint != "" {
		clientOpts = append(clientOpts, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(opts.Endpoint)
		})
	}
	if opts.UsePathStyle {
		clientOpts = append(clientOpts, func(o *s3.Options) {
			o.UsePathStyle = true
		})
	}
	client := s3.NewFromConfig(cfg, clientOpts...)
	return &S3Storage{client: client, bucket: opts.Bucket, cryptor: cryptor}, nil
}

// Encrypted reports whether objects will be encrypted at rest.
func (s *S3Storage) Encrypted() bool { return s.cryptor != nil && s.cryptor.Enabled() }

// Upload stores an object.
func (s *S3Storage) Upload(ctx context.Context, path string, r io.Reader, meta UploadMeta) (ObjectInfo, error) {
	plaintext, err := io.ReadAll(r)
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("read upload: %w", err)
	}
	payload, checksum, encrypted, compressed, err := processUpload(plaintext, meta, s.cryptor)
	if err != nil {
		return ObjectInfo{}, err
	}
	info := ObjectInfo{
		Path:       path,
		Size:       int64(len(plaintext)),
		Checksum:   checksum,
		Encrypted:  encrypted,
		Compressed: compressed,
		Modified:   time.Now().UTC(),
	}
	sidecarBytes, _ := json.Marshal(info)
	putInput := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(path),
		Body:   bytes.NewReader(payload),
		Metadata: map[string]string{
			"waltch-checksum":   checksum,
			"waltch-encrypted":  boolStr(encrypted),
			"waltch-compressed": boolStr(compressed),
			"waltch-size":       fmt.Sprintf("%d", len(plaintext)),
		},
	}
	if _, err := s.client.PutObject(ctx, putInput); err != nil {
		return ObjectInfo{}, fmt.Errorf("put object: %w", err)
	}
	// Persist sidecar so List/Stat work uniformly across backends.
	if _, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(path + ".wltmeta"),
		Body:   bytes.NewReader(sidecarBytes),
	}); err != nil {
		return ObjectInfo{}, fmt.Errorf("put sidecar: %w", err)
	}
	return info, nil
}

// Download returns the original plaintext bytes.
func (s *S3Storage) Download(ctx context.Context, path string) (io.ReadCloser, error) {
	info, err := s.Stat(ctx, path)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(path),
	})
	if err != nil {
		return nil, fmt.Errorf("get object: %w", err)
	}
	defer out.Body.Close()
	payload, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, fmt.Errorf("read object body: %w", err)
	}
	plaintext, err := processDownload(payload, info, s.cryptor)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(plaintext)), nil
}

// Stat returns object metadata, preferring the sidecar when present.
func (s *S3Storage) Stat(ctx context.Context, path string) (ObjectInfo, error) {
	sidecar, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(path + ".wltmeta"),
	})
	if err == nil {
		defer sidecar.Body.Close()
		var info ObjectInfo
		if err := json.NewDecoder(sidecar.Body).Decode(&info); err == nil {
			info.Path = path
			return info, nil
		}
	}
	head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(path),
	})
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("object %q not found: %w", path, err)
	}
	info := ObjectInfo{Path: path}
	if head.ContentLength != nil {
		info.Size = *head.ContentLength
	}
	if head.LastModified != nil {
		info.Modified = *head.LastModified
	}
	if head.Metadata != nil {
		info.Checksum = head.Metadata["waltch-checksum"]
		info.Encrypted = head.Metadata["waltch-encrypted"] == "true"
		info.Compressed = head.Metadata["waltch-compressed"] == "true"
		if sizeStr := head.Metadata["waltch-size"]; sizeStr != "" {
			var sz int64
			fmt.Sscanf(sizeStr, "%d", &sz)
			if sz > 0 {
				info.Size = sz
			}
		}
	}
	return info, nil
}

// List enumerates objects under prefix.
func (s *S3Storage) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	var out []ObjectInfo
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(prefix),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list objects: %w", err)
		}
		for _, obj := range page.Contents {
			key := aws.ToString(obj.Key)
			if strings.HasSuffix(key, ".wltmeta") {
				continue
			}
			info := ObjectInfo{
				Path:     key,
				Size:     aws.ToInt64(obj.Size),
				Modified: aws.ToTime(obj.LastModified).UTC(),
			}
			if stat, err := s.Stat(ctx, key); err == nil {
				info.Checksum = stat.Checksum
				info.Encrypted = stat.Encrypted
				info.Compressed = stat.Compressed
				if stat.Size > 0 {
					info.Size = stat.Size
				}
			}
			out = append(out, info)
		}
	}
	return out, nil
}

// Delete removes an object and its sidecar. Missing objects are not an error.
func (s *S3Storage) Delete(ctx context.Context, path string) error {
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(path),
	}); err != nil {
		var noSuch s3types.NoSuchKey
		if !isS3NoSuchKey(err, noSuch) {
			return fmt.Errorf("delete object: %w", err)
		}
	}
	_, _ = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(path + ".wltmeta"),
	})
	return nil
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// isS3NoSuchKey reports whether err is the provided NoSuchKey type.
// We avoid a typed comparison to keep the helper robust to wrapper errors.
func isS3NoSuchKey(err error, _ s3types.NoSuchKey) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "NoSuchKey") || strings.Contains(err.Error(), "NotFound")
}
