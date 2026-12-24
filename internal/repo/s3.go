// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/blob/s3"
	"github.com/kopia/kopia/repo/format"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3 says where a repository is in S3-compatible storage and how to log in.
// Connections always use TLS and always check the server's certificate.
type S3 struct {
	Endpoint string // "s3.example.com" or "https://s3.example.com:9000"
	Bucket   string // must already exist

	// Prefix is the folder in the bucket that holds the repository, such as
	// "backups/laptop". Slashes at either end make no difference. Without a
	// prefix the repository has the whole bucket to itself.
	Prefix string

	Region    string // optional; many servers don't need it
	AccessKey Secret
	SecretKey Secret

	// RootCA is one or more PEM certificates to trust instead of the system's,
	// for a server with a private certificate authority.
	RootCA []byte
}

// Secret is a credential. Formatting, logging or JSON-encoding it never shows
// it, so JSON does not round-trip.
type Secret struct {
	// A closure, because fmt prints the raw contents of a string it finds in an
	// unexported field; for a func, that is only an address.
	value func() string
}

// NewSecret wraps a credential.
func NewSecret(value string) Secret { return Secret{func() string { return value }} }

func (s Secret) reveal() string {
	if s.value == nil {
		return ""
	}
	return s.value()
}

const redactedSecret = "[secret]"

// String returns a fixed placeholder, never the credential.
func (s Secret) String() string { return redactedSecret }

// GoString is String for %#v.
func (s Secret) GoString() string { return redactedSecret }

// LogValue is String for slog, whose JSON output does not use String.
func (s Secret) LogValue() slog.Value { return slog.StringValue(redactedSecret) }

// options checks the settings and converts them to Kopia's.
func (c *S3) options() (*s3.Options, error) {
	endpoint := c.Endpoint
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	// No error here repeats the endpoint: someone may have put a password in it.
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("the S3 endpoint is not a valid address")
	}
	if u.Scheme != "https" {
		return nil, errors.New("the S3 endpoint must use https")
	}
	if u.Host == "" || (*u != url.URL{Scheme: u.Scheme, Host: u.Host} && *u != url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}) {
		return nil, errors.New("the S3 endpoint must be only a host name and optional port")
	}
	if c.Bucket == "" {
		return nil, errors.New("an S3 bucket is required")
	}
	// Without both keys, Kopia looks for others in the environment and asks the
	// local network for them.
	if c.AccessKey.reveal() == "" {
		return nil, errors.New("an S3 access key is required")
	}
	if c.SecretKey.reveal() == "" {
		return nil, errors.New("an S3 secret key is required")
	}
	if len(c.RootCA) > 0 && !x509.NewCertPool().AppendCertsFromPEM(c.RootCA) {
		return nil, errors.New("the S3 root CA has no PEM certificate in it")
	}

	// Kopia puts the prefix straight in front of each object name. Only the
	// final slash keeps "kauri" from matching what is in "kauri-other".
	prefix := strings.Trim(c.Prefix, "/")
	if prefix != "" {
		for part := range strings.SplitSeq(prefix, "/") {
			if part == "" || part == "." || part == ".." {
				return nil, fmt.Errorf("the S3 prefix %q has an empty, \".\" or \"..\" part", c.Prefix)
			}
		}
		prefix += "/"
	}
	return &s3.Options{
		Endpoint:        u.Host,
		BucketName:      c.Bucket,
		Prefix:          prefix,
		Region:          c.Region,
		AccessKeyID:     c.AccessKey.reveal(),
		SecretAccessKey: c.SecretKey.reveal(),
		RootCA:          c.RootCA,
	}, nil
}

func openS3(ctx context.Context, c *S3, create bool) (blob.Storage, error) {
	opt, err := c.options()
	if err != nil {
		return nil, err
	}
	return s3.New(ctx, opt, create)
}

// Variables only so that tests needn't wait this long.
var (
	// s3CheckTimeout limits the few small requests made before Kopia gets
	// involved.
	s3CheckTimeout = time.Minute

	// s3StallLimit is how long storage may do nothing useful before a watch
	// gives up on it.
	s3StallLimit = 5 * time.Minute
)

// checkS3Empty returns an error unless the bucket exists and has nothing under
// the prefix. It doesn't ask Kopia, which hides one object when it lists and
// can't tell a missing bucket from a missing object.
func checkS3Empty(ctx context.Context, c *S3) error {
	ctx, cancel := context.WithTimeout(ctx, s3CheckTimeout)
	defer cancel() // also ends the listing
	client, opt, err := newS3Client(c)
	if err != nil {
		return err
	}
	for o := range client.ListObjects(ctx, opt.BucketName, minio.ListObjectsOptions{
		Prefix: opt.Prefix, Recursive: true, MaxKeys: 1,
	}) {
		if o.Err != nil {
			return s3Error(opt, o.Err)
		}
		return fmt.Errorf("%w: %s", ErrTargetNotEmpty, s3Location(opt))
	}
	if err := ctx.Err(); err != nil { // the listing may have been cut short
		return s3Error(opt, err)
	}
	return nil
}

// readS3Format reads the object that identifies the repository.
func readS3Format(ctx context.Context, c *S3) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s3CheckTimeout)
	defer cancel()
	client, opt, err := newS3Client(c)
	if err != nil {
		return nil, err
	}
	o, err := client.GetObject(ctx, opt.BucketName, opt.Prefix+format.KopiaRepositoryBlobID, minio.GetObjectOptions{})
	if err != nil {
		return nil, s3Error(opt, err)
	}
	defer o.Close()                                   //nolint:errcheck // only read from
	data, err := io.ReadAll(io.LimitReader(o, 1<<20)) // it is about 1 KB
	if err != nil {
		return nil, s3Error(opt, err)
	}
	return data, nil
}

func newS3Client(c *S3) (*minio.Client, *s3.Options, error) {
	opt, err := c.options()
	if err != nil {
		return nil, nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true // the client makes one or two requests
	if len(opt.RootCA) > 0 {
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(opt.RootCA)
		transport.TLSClientConfig = &tls.Config{RootCAs: pool}
	}
	client, err := minio.New(opt.Endpoint, &minio.Options{
		Creds:      credentials.NewStaticV4(opt.AccessKeyID, opt.SecretAccessKey, ""),
		Secure:     true,
		Region:     opt.Region,
		Transport:  transport,
		MaxRetries: 3,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("the S3 settings are not valid: %w", err)
	}
	return client, opt, nil
}

func s3Error(opt *s3.Options, err error) error {
	var badCert *tls.CertificateVerificationError
	if errors.As(err, &badCert) {
		return fmt.Errorf("%w: %s: %w", ErrUntrustedCertificate, opt.Endpoint, badCert.Err)
	}
	var response minio.ErrorResponse
	if errors.As(err, &response) {
		switch response.Code {
		case minio.NoSuchBucket:
			return fmt.Errorf("%w: there is no bucket %q at %s", ErrTargetMissing, opt.BucketName, opt.Endpoint)
		case minio.NoSuchKey:
			return fmt.Errorf("%w: %s", ErrNotARepository, s3Location(opt))
		}
	}
	// The HTTP client has its own limits, such as 10 seconds for a TLS handshake.
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return fmt.Errorf("%w: %s: %w", ErrTargetNotResponding, s3Location(opt), err)
	}
	return fmt.Errorf("reaching %s: %w", s3Location(opt), err)
}

func s3Location(opt *s3.Options) string {
	return fmt.Sprintf("s3://%s/%s at %s", opt.BucketName, opt.Prefix, opt.Endpoint)
}
