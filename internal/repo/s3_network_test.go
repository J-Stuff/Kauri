// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// within fails the test if f takes longer than limit. Without it, a hang would
// only show as the whole test run timing out.
func within(t *testing.T, limit time.Duration, what string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- f() }()
	select {
	case err := <-done:
		t.Logf("%s took %v: %v", what, time.Since(start).Round(time.Millisecond), err)
		return err
	case <-time.After(limit):
		t.Fatalf("%s had not ended after %v", what, limit)
		return nil
	}
}

// bound is well above the limit TestMain sets, plus the pauses Kopia makes
// between tries, which nothing can interrupt.
const bound = time.Minute

func randomTree(t *testing.T, size int) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "big")
	data := make([]byte, size)
	rand.Read(data) //nolint:errcheck // never fails
	write(t, filepath.Join(src, "big.bin"), data)
	return src
}

func throughProxy(t *testing.T, s *s3Server, cfg repo.Config) (repo.Config, *proxy) {
	t.Helper()
	p := newProxy(t, s.addr)
	return withS3(t, cfg, func(c *repo.S3) { c.Endpoint = p.addr }), p
}

func TestS3CutConnectionRecordsNoBackup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	direct, id := s.createRepo(t)
	src := sourceTree(t)
	first := backup(t, openRepo(t, direct, id), src)

	cfg, p := throughProxy(t, s, direct)
	r, err := repo.Open(ctx, cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	big := randomTree(t, 60<<20)
	p.cutAfterBytes(5 << 20)
	err = within(t, bound, "the backup", func() error {
		_, err := r.Backup(ctx, big, repo.BackupOptions{})
		return err
	})
	if !p.isCut() {
		t.Fatal("the connection was never cut")
	}
	if err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want one about the network", err)
	}
	within(t, bound, "Close", func() error { return r.Close(ctx) }) //nolint:errcheck // may fail; must end

	p.set(proxyPass)
	cfg.StateDir = t.TempDir()
	r = openRepo(t, cfg, id)
	list, err := r.Backups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != first.ID {
		t.Errorf("backups = %+v, want only the first", list)
	}
	for _, b := range []struct{ id, src string }{{first.ID, src}, {backup(t, r, big).ID, big}} {
		dest := filepath.Join(t.TempDir(), "d")
		if err := r.Restore(ctx, b.id, dest, repo.RestoreOptions{}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		assertSameTree(t, b.src, dest)
	}
}

// A server can accept a connection and never answer, which is not an error to
// Kopia however long it lasts.
func TestS3SilentServerIsGivenUpOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	direct, id := s.createRepo(t)
	src := sourceTree(t)
	setup := openRepo(t, direct, id)
	backup(t, setup, src) // for Prune to delete
	b := backup(t, setup, src)
	big := randomTree(t, 1<<20)
	for name, use := range map[string]func(*repo.Repo) error{
		"Backup": func(r *repo.Repo) error {
			_, err := r.Backup(ctx, big, repo.BackupOptions{})
			return err
		},
		"Restore": func(r *repo.Repo) error {
			return r.Restore(ctx, b.ID, filepath.Join(t.TempDir(), "d"), repo.RestoreOptions{})
		},
		"Prune": func(r *repo.Repo) error {
			_, err := r.Prune(ctx, src, repo.Retention{Latest: 1}, nil)
			return err
		},
		"Maintain": func(r *repo.Repo) error { return r.Maintain(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, p := throughProxy(t, s, direct)
			r, err := repo.Open(ctx, cfg, id, testKey)
			if err != nil {
				t.Fatal(err)
			}
			p.set(proxyStall)
			if err := within(t, bound, name, func() error { return use(r) }); !errors.Is(err, repo.ErrTargetNotResponding) {
				t.Errorf("err = %v, want ErrTargetNotResponding", err)
			}
			within(t, bound, "Close", func() error { return r.Close(ctx) }) //nolint:errcheck // may fail; must end
		})
	}
	t.Run("Create and Open", func(t *testing.T) {
		t.Parallel()
		cfg, p := throughProxy(t, s, direct)
		p.set(proxyStall)
		createErr := within(t, bound, "Create", func() error {
			_, err := repo.Create(ctx, cfg, testKey)
			return err
		})
		openErr := within(t, bound, "Open", func() error {
			_, err := repo.Open(ctx, cfg, id, testKey)
			return err
		})
		if !errors.Is(createErr, repo.ErrTargetNotResponding) || !errors.Is(openErr, repo.ErrTargetNotResponding) {
			t.Errorf("Create = %v, Open = %v, want ErrTargetNotResponding", createErr, openErr)
		}
	})
}

// Go's HTTP client has limits of its own, shorter than Kauri's.
func TestS3TimeoutOfTheHTTPClientMeansNotResponding(t *testing.T) {
	t.Parallel()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close() //nolint:errcheck // nothing to lose
	client := http.Client{Transport: &http.Transport{TLSHandshakeTimeout: 50 * time.Millisecond}}
	_, err = client.Get("https://" + silent.Addr().String()) //nolint:bodyclose // there is no answer
	if err == nil {
		t.Fatal("a silent server answered")
	}
	if got := repo.S3Error(err); !errors.Is(got, repo.ErrTargetNotResponding) {
		t.Errorf("err = %v, want ErrTargetNotResponding", got)
	}
}

// Giving up on a silent server must not make backups over a slow line
// impossible: here one upload takes longer than the limit.
func TestS3SlowUploadIsNotGivenUpOn(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	direct, id := s.createRepo(t)
	cfg, p := throughProxy(t, s, direct)
	r := openRepo(t, cfg, id)
	p.limitRate(1 << 20)
	start := time.Now()
	if err := within(t, 2*time.Minute, "the backup", func() error {
		_, err := r.Backup(context.Background(), randomTree(t, 16<<20), repo.BackupOptions{})
		return err
	}); err != nil {
		t.Error(err)
	}
	if time.Since(start) < s3Limit {
		t.Error("the upload was too fast to show anything")
	}
}

func TestS3CancelEndsABackupOnADeadNetwork(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	direct, id := s.createRepo(t)
	big := randomTree(t, 1<<20)
	for name, mode := range map[string]proxyMode{"cut": proxyCut, "silent": proxyStall} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cfg, p := throughProxy(t, s, direct)
			r, err := repo.Open(ctx, cfg, id, testKey)
			if err != nil {
				t.Fatal(err)
			}
			p.set(mode)
			time.AfterFunc(time.Second, cancel)
			err = within(t, 20*time.Second, "the backup", func() error {
				_, err := r.Backup(ctx, big, repo.BackupOptions{})
				return err
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
			within(t, 10*time.Second, "Close", func() error { return r.Close(ctx) }) //nolint:errcheck // may fail; must end
		})
	}
}

// front is an HTTPS server that passes requests on to the S3 server. Unlike
// proxy it sees the requests, and intercept can answer them itself.
func (s *s3Server) front(t *testing.T, cfg repo.Config, intercept func(http.ResponseWriter, *http.Request) bool) repo.Config {
	t.Helper()
	ca, cert, key, err := makeCertificates()
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(s.ca)
	forward := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "https", Host: s.addr})
	forward.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	forward.ErrorLog = log.New(io.Discard, "", 0)
	h := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !intercept(w, r) {
			forward.ServeHTTP(w, r)
		}
	}))
	h.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	h.Config.ErrorLog = log.New(io.Discard, "", 0)
	h.StartTLS()
	t.Cleanup(h.Close)
	return withS3(t, cfg, func(c *repo.S3) { c.Endpoint, c.RootCA = h.URL, ca })
}

// recordWrites returns settings that lead to the same place, and a function that
// lists every request sent there so far that could change something.
func (s *s3Server) recordWrites(t *testing.T, cfg repo.Config) (repo.Config, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var writes []string
	cfg = s.front(t, cfg, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			mu.Lock()
			defer mu.Unlock()
			writes = append(writes, r.Method+" "+r.URL.Path)
		}
		return false
	})
	return cfg, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(writes)
	}
}

// A server or proxy may drop large requests after reading them. Kopia has a
// special case that stores an empty object and reports success when an upload
// ends in io.EOF. The S3 client reports a dropped request differently today;
// this fails if that changes.
func TestS3DroppedUploadsAreNotABackup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	direct, id := s.createRepo(t)
	var mu sync.Mutex
	dropped := map[string]bool{}
	cfg := s.front(t, direct, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut || r.ContentLength < 1<<20 {
			return false
		}
		io.Copy(io.Discard, r.Body) //nolint:errcheck // dropped either way
		mu.Lock()
		dropped[r.URL.Path] = true
		mu.Unlock()
		panic(http.ErrAbortHandler) // closes the connection
	})
	r := openRepo(t, cfg, id)
	err := within(t, 2*time.Minute, "the backup", func() error {
		_, err := r.Backup(ctx, randomTree(t, 5<<20), repo.BackupOptions{})
		return err
	})
	if err == nil {
		t.Error("the backup reported success")
	}
	if len(dropped) == 0 {
		t.Fatal("no upload was dropped")
	}
	for key, about := range s.objects(t, direct.S3.Bucket) {
		if dropped["/"+direct.S3.Bucket+"/"+key] {
			t.Errorf("%s was left behind: %s", key, about)
		}
	}
	list, err := openRepo(t, withS3(t, direct, func(*repo.S3) {}), id).Backups(ctx)
	if err != nil || len(list) != 0 {
		t.Errorf("Backups = %+v, %v, want none", list, err)
	}
}
