// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// s3Server is a VersityGW or MinIO process. All tests share one, each with its
// own bucket.
type s3Server struct {
	addr                 string // 127.0.0.1:port
	accessKey, secretKey string
	ca                   []byte // PEM
	client               *minio.Client
	stop                 func()
}

// sharedS3 starts the server on first use. TestMain stops it.
var sharedS3 = sync.OnceValues(func() (*s3Server, error) {
	if binary := os.Getenv("KAURI_TEST_MINIO"); binary != "" {
		return startS3Server(minioCommand(binary))
	}
	return startS3Server(versityCommand(os.Getenv("KAURI_TEST_VERSITYGW")))
})

var s3Started atomic.Bool

// s3Limit is how long the tests wait for a server that doesn't answer.
const s3Limit = 10 * time.Second

func TestMain(m *testing.M) {
	// The long backup must work with the limits that people have.
	if os.Getenv("KAURI_TEST_LONG") == "" {
		repo.SetS3Limits(s3Limit)
	}
	code := m.Run()
	if s3Started.Load() {
		if s, err := sharedS3(); err == nil {
			s.stop()
		}
	}
	os.Exit(code)
}

func s3ForTest(t *testing.T) *s3Server {
	t.Helper()
	if os.Getenv("KAURI_TEST_VERSITYGW") == "" && os.Getenv("KAURI_TEST_MINIO") == "" {
		t.Skip("neither KAURI_TEST_VERSITYGW nor KAURI_TEST_MINIO is set")
	}
	s3Started.Store(true)
	s, err := sharedS3()
	if err != nil {
		t.Fatalf("starting the S3 server: %v", err)
	}
	return s
}

// s3Command makes the command that starts a server at addr. dir has the
// certificate and key in certs, and an empty folder named root.
type s3Command func(addr, accessKey, secretKey, dir string) *exec.Cmd

func versityCommand(binary string) s3Command {
	return func(addr, accessKey, secretKey, dir string) *exec.Cmd {
		// The sidecar holds object metadata, so the server needs no xattrs and
		// runs the same way on every system. It must be outside the root.
		cmd := exec.Command(binary, "--quiet", "--port", addr,
			"--cert", filepath.Join(dir, "certs", "public.crt"), "--key", filepath.Join(dir, "certs", "private.key"),
			"posix", "--sidecar", filepath.Join(dir, "sidecar"), filepath.Join(dir, "root"))
		cmd.Env = append(os.Environ(), "ROOT_ACCESS_KEY="+accessKey, "ROOT_SECRET_KEY="+secretKey)
		return cmd
	}
}

func minioCommand(binary string) s3Command {
	return func(addr, accessKey, secretKey, dir string) *exec.Cmd {
		// MinIO looks for these two file names.
		cmd := exec.Command(binary, "server", "--quiet", "--address", addr,
			"--certs-dir", filepath.Join(dir, "certs"), filepath.Join(dir, "root"))
		cmd.Env = append(os.Environ(), "MINIO_ROOT_USER="+accessKey, "MINIO_ROOT_PASSWORD="+secretKey,
			"MINIO_BROWSER=off", "MINIO_UPDATE=off")
		return cmd
	}
}

func startS3Server(command s3Command) (_ *s3Server, err error) {
	dir, err := os.MkdirTemp("", "kauri-s3-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	for _, d := range []string{"root", "sidecar", "certs"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	ca, cert, key, err := makeCertificates()
	if err != nil {
		return nil, err
	}
	certFile, keyFile := filepath.Join(dir, "certs", "public.crt"), filepath.Join(dir, "certs", "private.key")
	if err := errors.Join(os.WriteFile(certFile, cert, 0o600), os.WriteFile(keyFile, key, 0o600)); err != nil {
		return nil, err
	}

	s := &s3Server{accessKey: "kauri-access-" + rand.Text(), secretKey: "kauri-secret-" + rand.Text(), ca: ca}
	// Another program can take the free port before the server does.
	for range 3 {
		if err = s.run(command, dir); err == nil {
			kill := s.stop
			s.stop = func() { kill(); os.RemoveAll(dir) }
			return s, nil
		}
	}
	return nil, err
}

func (s *s3Server) run(command s3Command, dir string) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	s.addr = l.Addr().String()
	if err := l.Close(); err != nil {
		return err
	}

	var output bytes.Buffer
	cmd := command(s.addr, s.accessKey, s.secretKey, dir)
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() {
		cmd.Wait() //nolint:errcheck // reported through output
		close(exited)
	}()
	s.stop = func() {
		cmd.Process.Kill() //nolint:errcheck // fails only if it already exited
		<-exited
	}

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(s.ca)
	s.client, err = minio.New(s.addr, &minio.Options{
		Creds:     credentials.NewStaticV4(s.accessKey, s.secretKey, ""),
		Secure:    true,
		Region:    "us-east-1",
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
	})
	if err != nil {
		s.stop()
		return err
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := s.client.ListBuckets(ctx)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-exited:
			return fmt.Errorf("%s exited: %s", cmd.Path, output.String())
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			s.stop()
			return fmt.Errorf("%s didn't answer: %w: %s", cmd.Path, err, output.String())
		}
	}
}

// makeCertificates returns a new CA, and a certificate and key it issued for
// this machine, all as PEM.
func makeCertificates() (ca, cert, key []byte, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	from, to := time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Kauri test CA"},
		NotBefore: from, NotAfter: to,
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Kauri test server"},
		NotBefore: from, NotAfter: to,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	caDER, err1 := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	leafDER, err2 := x509.CreateCertificate(rand.Reader, leafTemplate, caTemplate, &leafKey.PublicKey, caKey)
	keyDER, err3 := x509.MarshalPKCS8PrivateKey(leafKey)
	encode := func(kind string, der []byte) []byte {
		return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
	}
	return encode("CERTIFICATE", caDER), encode("CERTIFICATE", leafDER), encode("PRIVATE KEY", keyDER),
		errors.Join(err1, err2, err3)
}

// newBucket makes an empty bucket and returns the settings to reach it.
func (s *s3Server) newBucket(t *testing.T) repo.Config {
	t.Helper()
	bucket := "b-" + strings.ToLower(rand.Text())
	if err := s.client.MakeBucket(context.Background(), bucket, minio.MakeBucketOptions{}); err != nil {
		t.Fatalf("creating a bucket: %v", err)
	}
	return repo.Config{StateDir: t.TempDir(), S3: &repo.S3{
		Endpoint:  "https://" + s.addr,
		Bucket:    bucket,
		Prefix:    "kauri",
		AccessKey: repo.NewSecret(s.accessKey),
		SecretKey: repo.NewSecret(s.secretKey),
		RootCA:    s.ca,
	}}
}

// createRepo makes a bucket with a repository in it.
func (s *s3Server) createRepo(t *testing.T) (repo.Config, string) {
	t.Helper()
	cfg := s.newBucket(t)
	id, err := repo.Create(context.Background(), cfg, testKey)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return cfg, id
}

// objects describes everything in a bucket. The server's times are in whole
// seconds, so writing the same contents again at once may not show; see
// recordWrites.
func (s *s3Server) objects(t *testing.T, bucket string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for o := range s.client.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			t.Fatalf("listing %s: %v", bucket, o.Err)
		}
		found[o.Key] = fmt.Sprintf("%d bytes, %s, %s", o.Size, o.ETag, o.LastModified.Format(time.RFC3339Nano))
	}
	return found
}

func (s *s3Server) put(t *testing.T, bucket, key string, data []byte) {
	t.Helper()
	_, err := s.client.PutObject(context.Background(), bucket, key, bytes.NewReader(data), int64(len(data)),
		minio.PutObjectOptions{DisableMultipart: true})
	if err != nil {
		t.Fatalf("writing %s: %v", key, err)
	}
}

func (s *s3Server) get(t *testing.T, bucket, key string) []byte {
	t.Helper()
	o, err := s.client.GetObject(context.Background(), bucket, key, minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	data, err := io.ReadAll(o)
	if err != nil {
		t.Fatalf("reading %s: %v", key, err)
	}
	return data
}

// proxy passes TCP connections on to the S3 server until told to misbehave.
type proxy struct {
	addr   string
	target string

	mu       sync.Mutex
	mode     proxyMode
	cutAfter int64 // bytes still to pass towards the server, if above zero
	rate     int64 // bytes per second towards the server, if above zero
	conns    map[net.Conn]bool

	line sync.Mutex // held while sending at a limited rate, which all share
}

type proxyMode int

const (
	proxyPass  proxyMode = iota
	proxyCut             // close every connection
	proxyStall           // keep connections open but pass nothing on
)

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{addr: l.Addr().String(), target: target, conns: map[net.Conn]bool{}}
	t.Cleanup(func() {
		l.Close()
		p.set(proxyCut)
	})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p
}

func (p *proxy) serve(client net.Conn) {
	server, err := net.Dial("tcp", p.target)
	if err != nil {
		client.Close()
		return
	}
	p.mu.Lock()
	if p.mode == proxyCut {
		p.mu.Unlock()
		client.Close()
		server.Close()
		return
	}
	p.conns[client], p.conns[server] = true, true
	p.mu.Unlock()
	go p.copy(server, client, true)
	p.copy(client, server, false)
}

func (p *proxy) copy(dst, src net.Conn, toServer bool) {
	defer func() {
		dst.Close()
		src.Close()
		p.mu.Lock()
		delete(p.conns, dst)
		delete(p.conns, src)
		p.mu.Unlock()
	}()
	buf := make([]byte, 16<<10)
	for {
		n, err := src.Read(buf)
		if err != nil {
			return
		}
		if !p.pass(n, toServer) {
			continue // stalled: swallow it
		}
		if _, err := dst.Write(buf[:n]); err != nil {
			return
		}
	}
}

func (p *proxy) pass(n int, toServer bool) bool {
	p.mu.Lock()
	cut := false
	if toServer && p.cutAfter > 0 {
		p.cutAfter -= int64(n)
		cut = p.cutAfter <= 0
	}
	mode, rate := p.mode, p.rate
	p.mu.Unlock()
	if toServer && rate > 0 {
		p.line.Lock()
		time.Sleep(time.Duration(n) * time.Second / time.Duration(rate))
		p.line.Unlock()
	}
	if cut {
		p.set(proxyCut)
	}
	return mode == proxyPass
}

func (p *proxy) set(mode proxyMode) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode, p.cutAfter = mode, 0
	if mode == proxyPass || mode == proxyCut {
		for c := range p.conns {
			c.Close()
		}
	}
}

// cutAfterBytes arranges a cut once that much more has gone to the server.
func (p *proxy) cutAfterBytes(n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutAfter = n
}

func (p *proxy) limitRate(bytesPerSecond int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rate = bytesPerSecond
}

func (p *proxy) isCut() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode == proxyCut
}
