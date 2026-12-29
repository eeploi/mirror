// Package store is the bucket the mirror copies to.
package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Store is the bucket. It has no delete: the program never deletes.
type Store interface {
	Put(ctx context.Context, key string, body io.ReadSeeker, size int64, contentType, cacheControl string) error
	Get(ctx context.Context, key string) ([]byte, error) // ErrNotFound if missing
	List(ctx context.Context, prefix string) (map[string]Object, error)
	Copy(ctx context.Context, from, to, contentType, cacheControl string) error
}

// Object is what a list returns for a key.
type Object struct {
	Size int64
	ETag string // without quotes
}

// ErrNotFound is a key the bucket doesn't have, or a file the publisher doesn't serve.
var ErrNotFound = errors.New("not found")

// Cache-Control on each upload: the pool's files never change, everything else always can.
const (
	CacheImmutable = "public, max-age=31536000, immutable"
	CacheNone      = "no-cache"
)

// target is a storage provider. Each has its own secrets, read from the environment.
type target struct {
	bucket   string
	endpoint string // %s is the account
	account  string // the names of the environment variables
	keyID    string
	secret   string
}

var targets = map[string]target{
	"cloudflare-r2": {
		bucket:   "mirror-eeloo-org",
		endpoint: "https://%s.eu.r2.cloudflarestorage.com",
		account:  "CLOUDFLARE_ACCOUNT_ID",
		keyID:    "CLOUDFLARE_R2_ACCESS_KEY_ID",
		secret:   "CLOUDFLARE_R2_SECRET_ACCESS_KEY",
	},
}

var accountRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Open opens a target's bucket with the secrets in the environment.
func Open(name string) (Store, error) {
	t, ok := targets[name]
	if !ok {
		return nil, fmt.Errorf("unknown target %q", name)
	}
	account, keyID, secret := os.Getenv(t.account), os.Getenv(t.keyID), os.Getenv(t.secret)
	for _, env := range []string{t.account, t.keyID, t.secret} {
		if os.Getenv(env) == "" {
			return nil, fmt.Errorf("%s is not set", env)
		}
	}
	if !accountRE.MatchString(account) {
		return nil, fmt.Errorf("%s is not an account ID", t.account)
	}
	return newS3Store(fmt.Sprintf(t.endpoint, account), t.bucket, keyID, secret, account), nil
}

// newS3Store opens a bucket; hide is kept out of its errors.
func newS3Store(endpoint, bucket, keyID, secret, hide string) *s3Store {
	client := s3.New(s3.Options{
		Region:       "auto",
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: keyID, SecretAccessKey: secret}, nil
		}),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &s3Store{client: client, bucket: bucket, hide: hide}
}

// s3Store is a bucket behind an S3 API.
type s3Store struct {
	client *s3.Client
	bucket string
	hide   string // the account, kept out of errors: they reach the page
}

func (s *s3Store) clean(err error) error {
	if err == nil || s.hide == "" || !strings.Contains(err.Error(), s.hide) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), s.hide, "<account>"))
}

func (s *s3Store) Put(ctx context.Context, key string, body io.ReadSeeker, size int64, contentType, cacheControl string) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, Body: body, ContentLength: &size,
		ContentType: &contentType, CacheControl: &cacheControl,
	})
	return s.clean(err)
}

func (s *s3Store) Get(ctx context.Context, key string) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		if errors.As(err, new(*types.NoSuchKey)) {
			return nil, ErrNotFound
		}
		return nil, s.clean(err)
	}
	defer out.Body.Close()
	data, err := io.ReadAll(out.Body)
	return data, s.clean(err)
}

func (s *s3Store) List(ctx context.Context, prefix string) (map[string]Object, error) {
	out := map[string]Object{}
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &prefix})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, s.clean(err)
		}
		for _, o := range page.Contents {
			out[aws.ToString(o.Key)] = Object{Size: aws.ToInt64(o.Size), ETag: strings.Trim(aws.ToString(o.ETag), `"`)}
		}
	}
	return out, nil
}

func (s *s3Store) Copy(ctx context.Context, from, to, contentType, cacheControl string) error {
	source := s.bucket + "/" + strings.ReplaceAll((&url.URL{Path: from}).EscapedPath(), "+", "%2B")
	_, err := s.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: &s.bucket, Key: &to, CopySource: &source,
		MetadataDirective: types.MetadataDirectiveReplace, ContentType: &contentType, CacheControl: &cacheControl,
	})
	return s.clean(err)
}

// PutBytes uploads a small file.
func PutBytes(ctx context.Context, st Store, key string, data []byte, contentType, cacheControl string) error {
	return st.Put(ctx, key, bytes.NewReader(data), int64(len(data)), contentType, cacheControl)
}
