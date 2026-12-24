// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/recoverykey"
	"github.com/j-stuff/kauri/internal/repo"
	"github.com/minio/minio-go/v7"
)

// withS3 returns a copy of cfg with fresh local state and its S3 settings
// changed.
func withS3(t *testing.T, cfg repo.Config, change func(*repo.S3)) repo.Config {
	t.Helper()
	c := *cfg.S3
	change(&c)
	return repo.Config{S3: &c, StateDir: t.TempDir()}
}

func TestS3RestoreMatchesSourceAfterReopening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := sourceTree(t)
	cfg, id := s3ForTest(t).createRepo(t)
	r, err := repo.Open(ctx, cfg, id, testKey)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	b := backup(t, r, src)
	if len(b.Problems) != 0 {
		t.Fatalf("problems = %v", b.Problems)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// A different machine: same target and key, no local state.
	cfg.StateDir = t.TempDir()
	r = openRepo(t, cfg, id)
	dest := filepath.Join(t.TempDir(), "restored")
	if err := r.Restore(ctx, b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	assertSameTree(t, src, dest)
}

func TestConfigNeedsExactlyOneTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	both := newConfig(t)
	both.S3 = &repo.S3{
		Endpoint: "127.0.0.1:1", Bucket: "bucket",
		AccessKey: repo.NewSecret("a"), SecretKey: repo.NewSecret("s"),
	}
	for name, cfg := range map[string]repo.Config{
		"neither": {StateDir: t.TempDir()},
		"both":    both,
	} {
		_, createErr := repo.Create(ctx, cfg, testKey)
		_, openErr := repo.Open(ctx, cfg, "id", testKey)
		for _, err := range []error{createErr, openErr} {
			if err == nil || !strings.Contains(err.Error(), "either a folder or S3") {
				t.Errorf("%s: err = %v, want one about choosing a target", name, err)
			}
		}
	}
	if n := len(readTree(t, both.Path)); n != 1 {
		t.Errorf("the folder was changed: %d entries", n)
	}
}

// These settings must be refused before anything is sent, so the endpoint is a
// listener that fails the test when something connects.
func TestS3RefusesUnsafeSettings(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Error("connected to the endpoint")
			c.Close()
		}
	}()
	addr := l.Addr().String()
	good := repo.Config{S3: &repo.S3{
		Endpoint: addr, Bucket: "bucket", Prefix: "kauri",
		AccessKey: repo.NewSecret("access"), SecretKey: repo.NewSecret("secret"),
	}}
	tests := []struct {
		name   string
		change func(*repo.S3)
		want   string
	}{
		{"http", func(c *repo.S3) { c.Endpoint = "http://" + addr }, "must use https"},
		{"HTTP in capitals", func(c *repo.S3) { c.Endpoint = "HTTP://" + addr }, "must use https"},
		{"another scheme", func(c *repo.S3) { c.Endpoint = "ftp://" + addr }, "must use https"},
		{"no endpoint", func(c *repo.S3) { c.Endpoint = "" }, "endpoint"},
		{"endpoint with a path", func(c *repo.S3) { c.Endpoint = "https://" + addr + "/bucket" }, "endpoint"},
		{"endpoint with a query", func(c *repo.S3) { c.Endpoint = "https://" + addr + "?hunter2" }, "endpoint"},
		{"endpoint with a login", func(c *repo.S3) { c.Endpoint = "https://user:hunter2@" + addr }, "endpoint"},
		{"unreadable endpoint", func(c *repo.S3) { c.Endpoint = "https://user:hunter2@[" }, "endpoint"},
		{"no bucket", func(c *repo.S3) { c.Bucket = "" }, "bucket"},
		// Kopia would look for credentials in the environment and on the network.
		{"no access key", func(c *repo.S3) { c.AccessKey = repo.Secret{} }, "access key"},
		{"no secret key", func(c *repo.S3) { c.SecretKey = repo.NewSecret("") }, "secret key"},
		{"prefix leading elsewhere", func(c *repo.S3) { c.Prefix = "kauri/../photos" }, "prefix"},
		{"prefix with an empty part", func(c *repo.S3) { c.Prefix = "kauri//x" }, "prefix"},
		{"root CA that isn't one", func(c *repo.S3) { c.RootCA = []byte("junk") }, "root CA"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := withS3(t, good, tc.change)
			_, createErr := repo.Create(context.Background(), cfg, testKey)
			_, openErr := repo.Open(context.Background(), cfg, "id", testKey)
			for _, err := range []error{createErr, openErr} {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("err = %v, want one containing %q", err, tc.want)
				}
				if err != nil && strings.Contains(err.Error(), "hunter2") {
					t.Errorf("the error shows a password: %v", err)
				}
			}
		})
	}
}

func TestS3UntrustedCertificateIsRefused(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	cfg, id := s.createRepo(t)
	otherCA, _, _, err := makeCertificates()
	if err != nil {
		t.Fatal(err)
	}
	for name, ca := range map[string][]byte{"no custom CA": nil, "a different CA": otherCA} {
		t.Run(name, func(t *testing.T) {
			cfg := withS3(t, cfg, func(c *repo.S3) { c.RootCA = ca })
			_, createErr := repo.Create(context.Background(), cfg, testKey)
			_, openErr := repo.Open(context.Background(), cfg, id, testKey)
			for _, err := range []error{createErr, openErr} {
				if !errors.Is(err, repo.ErrUntrustedCertificate) || !strings.Contains(err.Error(), s.addr) {
					t.Errorf("err = %v, want ErrUntrustedCertificate naming %s", err, s.addr)
				}
			}
		})
	}
}

func TestS3CreateRefusesUnsafeTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	t.Run("missing bucket is not created", func(t *testing.T) {
		cfg := withS3(t, s.newBucket(t), func(c *repo.S3) { c.Bucket = "missing-" + c.Bucket })
		if _, err := repo.Create(ctx, cfg, testKey); !errors.Is(err, repo.ErrTargetMissing) {
			t.Errorf("err = %v, want ErrTargetMissing", err)
		}
		if found, err := s.client.BucketExists(ctx, cfg.S3.Bucket); err != nil || found {
			t.Errorf("BucketExists = %v, %v", found, err)
		}
	})
	t.Run("empty key", func(t *testing.T) {
		cfg := s.newBucket(t)
		if _, err := repo.Create(ctx, cfg, recoverykey.Key{}); err == nil {
			t.Error("a repository was created without a key")
		}
		if n := len(s.objects(t, cfg.S3.Bucket)); n != 0 {
			t.Errorf("%d objects were written", n)
		}
	})
	for _, tc := range []struct{ name, prefix, object string }{
		{"object in the prefix", "kauri", "kauri/photo.jpg"},
		{"object deep in the prefix", "/kauri/", "kauri/a/b/photo.jpg"},
		// Kopia leaves this one out when it lists a bucket.
		{"Kopia's own settings object", "kauri", "kauri/.storageconfig"},
		{"no prefix means the whole bucket", "", "photos/photo.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := withS3(t, s.newBucket(t), func(c *repo.S3) { c.Prefix = tc.prefix })
			s.put(t, cfg.S3.Bucket, tc.object, []byte("{}"))
			before := s.objects(t, cfg.S3.Bucket)
			if _, err := repo.Create(ctx, cfg, testKey); !errors.Is(err, repo.ErrTargetNotEmpty) {
				t.Errorf("err = %v, want ErrTargetNotEmpty", err)
			}
			if after := s.objects(t, cfg.S3.Bucket); !maps.Equal(before, after) {
				t.Errorf("bucket went from %v to %v", before, after)
			}
		})
	}
}

func TestS3OpenRefusesAnythingButTheExpectedRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	cfg, id := s.createRepo(t)
	other, _ := s.createRepo(t)
	cfg, writes := s.recordWrites(t, cfg)
	other, otherWrites := s.recordWrites(t, other)
	empty, emptyWrites := s.recordWrites(t, s.newBucket(t))
	same := func(*repo.S3) {}
	tests := []struct {
		name   string
		cfg    repo.Config
		change func(*repo.S3)
		id     string
		key    recoverykey.Key
		want   error
	}{
		{"missing bucket", cfg, func(c *repo.S3) { c.Bucket = "missing-" + c.Bucket }, id, testKey, repo.ErrTargetMissing},
		{"missing bucket, known region", cfg, func(c *repo.S3) {
			c.Bucket, c.Region = "missing-"+c.Bucket, "us-east-1"
		}, id, testKey, repo.ErrTargetMissing},
		{"empty bucket", empty, same, id, testKey, repo.ErrNotARepository},
		{"another prefix", cfg, func(c *repo.S3) { c.Prefix = "kaur" }, id, testKey, repo.ErrNotARepository},
		{"someone else's repository", other, same, id, testKey, repo.ErrWrongRepository},
		{"no expected ID", cfg, same, "", testKey, repo.ErrWrongRepository},
		{"no key", cfg, same, id, recoverykey.Key{}, repo.ErrWrongKey},
		{"wrong key", cfg, same, id, newKey(), repo.ErrWrongKey},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bucket := tc.cfg.S3.Bucket
			before := s.objects(t, bucket)
			cfg := withS3(t, tc.cfg, tc.change)
			r, err := repo.Open(ctx, cfg, tc.id, tc.key)
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if r != nil {
				r.Close(ctx)
			}
			if after := s.objects(t, bucket); !maps.Equal(before, after) {
				t.Errorf("bucket went from %v to %v", before, after)
			}
			for _, w := range slices.Concat(writes(), otherWrites(), emptyWrites()) {
				t.Errorf("the refused open sent %s", w)
			}
			if left := filesHolding(t, cfg.StateDir, s.secretKey); len(left) != 0 {
				t.Errorf("credentials were left in %v", left)
			}
		})
	}
}

// Kopia's folder storage writes to the target when it is only opened. This
// shows that its S3 storage does not.
func TestS3OpenAloneWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	cfg, id := s.createRepo(t)
	cfg, writes := s.recordWrites(t, cfg)
	before := s.objects(t, cfg.S3.Bucket)
	r, err := repo.Open(ctx, cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Backups(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if after := s.objects(t, cfg.S3.Bucket); !maps.Equal(before, after) {
		t.Errorf("bucket went from %v to %v", before, after)
	}
	for _, w := range writes() {
		t.Errorf("opening sent %s", w)
	}

	// Show that a write would have been seen.
	backup(t, openRepo(t, cfg, id), sourceTree(t))
	if len(writes()) == 0 {
		t.Error("a backup's writes weren't recorded")
	}
}

func TestS3PrefixesInOneBucketStaySeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	base := s.newBucket(t)
	// The longer names are made first: "kauri" must not see them as its own.
	ids, backups := map[string]string{}, map[string]string{}
	for _, prefix := range []string{"kauri-other", "team/kauri", "kauri"} {
		cfg := withS3(t, base, func(c *repo.S3) { c.Prefix = prefix })
		id, err := repo.Create(ctx, cfg, testKey)
		if err != nil {
			t.Fatalf("creating %s: %v", prefix, err)
		}
		src := filepath.Join(t.TempDir(), "s")
		write(t, filepath.Join(src, "f.txt"), []byte(prefix))
		ids[prefix], backups[prefix] = id, backup(t, openRepo(t, cfg, id), src).ID
	}
	for key := range s.objects(t, base.S3.Bucket) {
		if !strings.HasPrefix(key, "kauri/") && !strings.HasPrefix(key, "kauri-other/") && !strings.HasPrefix(key, "team/kauri/") {
			t.Errorf("%s is outside every prefix", key)
		}
	}
	for prefix, id := range ids {
		// However the slashes are written, it is the same place.
		cfg := withS3(t, base, func(c *repo.S3) { c.Prefix = "/" + prefix + "/" })
		r := openRepo(t, cfg, id)
		list, err := r.Backups(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].ID != backups[prefix] {
			t.Errorf("%s lists %+v, want only %s", prefix, list, backups[prefix])
		}
		dest := filepath.Join(t.TempDir(), "d")
		if err := r.Restore(ctx, backups[prefix], dest, repo.RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(dest, "f.txt")); string(got) != prefix {
			t.Errorf("%s restored %q", prefix, got)
		}
	}
}

func TestS3WithoutPrefixUsesTheWholeBucket(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	cfg := withS3(t, s.newBucket(t), func(c *repo.S3) { c.Prefix = "" })
	id, err := repo.Create(context.Background(), cfg, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.objects(t, cfg.S3.Bucket)["kopia.repository"]; !ok {
		t.Error("the repository isn't at the top of the bucket")
	}
	openRepo(t, withS3(t, cfg, func(c *repo.S3) { c.Prefix = "/" }), id)
}

func TestSecretsAreNeverShown(t *testing.T) {
	t.Parallel()
	const access, secret = "ACCESS-7f3a", "SECRET-9b1c"
	cfg := repo.Config{Path: "p", S3: &repo.S3{
		Endpoint: "s3.example.com", AccessKey: repo.NewSecret(access), SecretKey: repo.NewSecret(secret),
	}}
	inUnexportedField := struct{ s3 repo.S3 }{*cfg.S3}
	var shown strings.Builder
	for _, v := range []any{cfg, &cfg, *cfg.S3, cfg.S3, cfg.S3.SecretKey, inUnexportedField} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&shown, verb+"\n", v)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		shown.Write(data)
		slog.New(slog.NewTextHandler(&shown, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&shown, nil)).Info("m", "v", v)
	}
	for _, s := range []string{access, secret} {
		for _, form := range []string{s, fmt.Sprintf("%x", s)} {
			if strings.Contains(shown.String(), form) {
				t.Errorf("%q is shown", form)
			}
		}
	}
}

func TestS3WrongCredentialsFailWithoutShowingThem(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	cfg, id := s.createRepo(t)
	const wrong = "WRONG-credential-51e2"
	for name, change := range map[string]func(*repo.S3){
		"access key": func(c *repo.S3) { c.AccessKey = repo.NewSecret(wrong) },
		"secret key": func(c *repo.S3) { c.SecretKey = repo.NewSecret(wrong) },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := withS3(t, cfg, change)
			_, createErr := repo.Create(context.Background(), cfg, testKey)
			_, openErr := repo.Open(context.Background(), cfg, id, testKey)
			for _, err := range []error{createErr, openErr} {
				if err == nil {
					t.Error("wrong credentials were accepted")
					continue
				}
				for _, secret := range []string{wrong, s.accessKey, s.secretKey} {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("the error shows a credential: %v", err)
					}
				}
			}
		})
	}
}

// filesHolding lists the files under dir that contain text.
func filesHolding(t *testing.T, dir, text string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if bytes.Contains(data, []byte(text)) {
			found = append(found, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// Kopia wants the credentials in a file, which is only there while it opens the
// repository. v0.1.0-beta.1 left it behind.
func TestS3CredentialsAreNotLeftOnDisk(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	cfg, id := s.createRepo(t)
	write(t, filepath.Join(cfg.StateDir, id+".config"), []byte(s.secretKey))
	r := openRepo(t, cfg, id)
	b := backup(t, r, sourceTree(t))
	if err := r.Maintain(context.Background()); err != nil {
		t.Error(err)
	}
	if err := r.Restore(context.Background(), b.ID, filepath.Join(t.TempDir(), "d"), repo.RestoreOptions{}); err != nil {
		t.Error(err)
	}
	if found := filesHolding(t, cfg.StateDir, s.secretKey); len(found) > 0 {
		t.Errorf("the secret key is in %v", found)
	}

	if _, err := repo.Open(context.Background(), cfg, id, newKey()); err == nil {
		t.Error("opened with another key")
	}
	if found := filesHolding(t, cfg.StateDir, s.secretKey); len(found) > 0 {
		t.Errorf("after a failure the secret key is in %v", found)
	}
}

func TestS3RestoreOfDamagedRepositoryFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := s3ForTest(t)
	src := sourceTree(t)
	for _, damage := range []string{"changed", "missing"} {
		t.Run(damage, func(t *testing.T) {
			cfg, id := s.createRepo(t)
			b := backup(t, openRepo(t, cfg, id), src)
			damaged := 0
			for key := range s.objects(t, cfg.S3.Bucket) {
				data := s.get(t, cfg.S3.Bucket, key)
				if len(data) < 1<<20 { // only the packs holding file data
					continue
				}
				damaged++
				if damage == "missing" {
					if err := s.client.RemoveObject(ctx, cfg.S3.Bucket, key, minio.RemoveObjectOptions{}); err != nil {
						t.Fatal(err)
					}
					continue
				}
				for i := 0; i < len(data); i += 4096 {
					data[i] ^= 0xff
				}
				s.put(t, cfg.S3.Bucket, key, data)
			}
			if damaged == 0 {
				t.Fatal("found no pack to damage")
			}
			cfg.StateDir = t.TempDir() // no cached copies
			r := openRepo(t, cfg, id)
			if err := r.Restore(ctx, b.ID, filepath.Join(t.TempDir(), "d"), repo.RestoreOptions{}); err == nil {
				t.Error("the restore reported success")
			}
		})
	}
}

// TestS3RecoveryKitWorksWithStockKopia types the commands of a recovery kit, as
// TestRecoveryKitWorksWithStockKopia in internal/agent does for a folder.
func TestS3RecoveryKitWorksWithStockKopia(t *testing.T) {
	t.Parallel()
	tool := os.Getenv("KAURI_STOCK_KOPIA")
	if tool == "" {
		t.Skip("KAURI_STOCK_KOPIA is not set")
	}
	s := s3ForTest(t)
	cfg := s.newBucket(t)
	ctx := context.Background()
	a, err := agent.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	made, err := a.CreateRepository(ctx, "cloud",
		agent.Target{S3: &agent.S3Target{Endpoint: cfg.S3.Endpoint, Bucket: cfg.S3.Bucket, Prefix: cfg.S3.Prefix, RootCA: string(s.ca)}},
		agent.Credentials{S3AccessKey: s.accessKey, S3SecretKey: s.secretKey})
	if err != nil {
		t.Fatal(err)
	}
	inKit := func(pattern string) string {
		t.Helper()
		found := regexp.MustCompile(pattern).FindStringSubmatch(made.Text)
		if found == nil {
			t.Fatalf("no %s in the kit", pattern)
		}
		return found[1]
	}
	key, err := recoverykey.Parse(inKit(`Recovery key: +(\S+)`))
	if err != nil {
		t.Fatal(err)
	}
	r, err := repo.Open(ctx, cfg, inKit(`Repository ID: +(\S+)`), key)
	if err != nil {
		t.Fatal(err)
	}
	src := sourceTree(t)
	backup(t, r, src)
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}

	var commands []string
	for line := range strings.Lines(made.Text) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "kopia ") {
			commands = append(commands, line)
		}
	}
	if len(commands) != 3 {
		t.Fatalf("the kit has %d commands, want connect, list and restore", len(commands))
	}
	dir, dest := t.TempDir(), filepath.Join(t.TempDir(), "restored")
	write(t, filepath.Join(dir, "ca.pem"), s.ca) // the kit says to put it there
	// Nothing here needs quoting, so this works without a shell.
	id := ""
	for i, line := range commands {
		fill := strings.NewReplacer("SECRET-KEY", s.secretKey, "ACCESS-KEY", s.accessKey, "BACKUP-ID", id, "FOLDER", dest)
		var args []string
		for _, word := range strings.Fields(line)[1:] {
			args = append(args, fill.Replace(word))
		}
		cmd := exec.Command(tool, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"KOPIA_PASSWORD="+key.Reveal(), // typed at a prompt in real life
			"KOPIA_CHECK_FOR_UPDATES=false",
			"KOPIA_CONFIG_PATH="+filepath.Join(dir, "kopia.config"),
			"KOPIA_LOG_DIR="+filepath.Join(dir, "logs"),
			"KOPIA_CACHE_DIRECTORY="+filepath.Join(dir, "cache"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", line, err, out)
		}
		if i == 1 {
			if id = regexp.MustCompile(`\bk[0-9a-f]{32}\b`).FindString(string(out)); id == "" {
				t.Fatalf("no backup ID in the list:\n%s", out)
			}
		}
	}
	assertSameTreeFromKopia(t, src, dest)
}
