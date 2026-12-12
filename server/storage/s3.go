// Package storage stores files in the S3-compatible bucket behind the CDN.
package storage

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/crestalnetwork/intentkit/server/config"
)

// S3 implements tool.Storage. Keys are prefixed with the environment name,
// so environments can share a bucket.
type S3 struct {
	client *s3.Client
	bucket string
	prefix string
	cdn    string
}

// New returns the store, or nil when object storage is not configured.
func New(cfg *config.Config, hc *http.Client) *S3 {
	c := cfg.S3
	if !c.Enabled() {
		return nil
	}
	opts := s3.Options{
		Region:     cmp.Or(c.Region, "us-east-1"),
		HTTPClient: hc,
	}
	if c.AccessKeyID != "" {
		opts.Credentials = credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, "")
	}
	if c.EndpointURL != "" {
		opts.BaseEndpoint = aws.String(c.EndpointURL)
		opts.UsePathStyle = true
	}
	return &S3{
		client: s3.New(opts),
		bucket: c.Bucket,
		prefix: cmp.Or(cfg.Env, "local") + "/",
		cdn:    strings.TrimRight(c.CDNURL, "/"),
	}
}

// Put uploads data and returns its CDN URL.
func (s *S3) Put(ctx context.Context, key string, data []byte, contentType string) (string, error) {
	full := s.prefix + strings.TrimLeft(key, "/")
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:             aws.String(s.bucket),
		Key:                aws.String(full),
		Body:               bytes.NewReader(data),
		ContentLength:      aws.Int64(int64(len(data))),
		ContentType:        aws.String(contentType),
		ContentDisposition: aws.String("inline"),
	})
	if err != nil {
		return "", err
	}
	return s.cdn + "/" + full, nil
}

// IsOwnURL reports whether url is already on the CDN.
func (s *S3) IsOwnURL(url string) bool {
	return strings.HasPrefix(url, s.cdn+"/")
}

// Relative strips the CDN base, giving the path stored in the database.
func (s *S3) Relative(url string) string {
	return strings.TrimPrefix(url, s.cdn+"/")
}

// Bootstrap initializes a new local bucket. Existing policies are left intact.
func (s *S3) Bootstrap(ctx context.Context) error {
	bucket := aws.String(s.bucket)
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: bucket})
	if err == nil {
		return nil
	}
	var httpErr *smithyhttp.ResponseError
	if !errors.As(err, &httpErr) || httpErr.HTTPStatusCode() != http.StatusNotFound {
		return err
	}
	if _, err = s.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: bucket}); err != nil {
		return err
	}
	policy := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["*"]},"Action":["s3:GetObject"],"Resource":[%q]}]}`, "arn:aws:s3:::"+s.bucket+"/*")
	_, err = s.client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: bucket, Policy: &policy})
	return err
}
