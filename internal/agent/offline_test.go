// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/recoverykey"
	"github.com/j-stuff/kauri/internal/repo"
)

const someID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestReadKit(t *testing.T) {
	key, err := recoverykey.Generate()
	if err != nil {
		t.Fatal(err)
	}
	text := func(target Target, user string) string {
		return kitText(Repository{Name: "disk", ID: someID, Target: target, Created: time.Now()},
			secrets{RecoveryKey: key.Reveal(), Credentials: Credentials{SMBUser: user}})
	}
	s3 := S3Target{Endpoint: "s3.example.com:9000", Bucket: "my-bucket", Prefix: "a b/it's", Region: "eu-west-1"}
	bare := S3Target{Endpoint: "s3.example.com", Bucket: "my-bucket"}
	folder := Target{Path: "/mnt/it's a disk"}
	for name, test := range map[string]struct {
		text string
		want Target
	}{
		"a folder":          {text(folder, ""), folder},
		"a share":           {text(Target{Path: `\\nas\back up\kauri`}, `NAS\me`), Target{Path: `\\nas\back up\kauri`}},
		"S3":                {text(Target{S3: &s3}, ""), Target{S3: &s3}},
		"S3 without extras": {text(Target{S3: &bare}, ""), Target{S3: &bare}},
		// What mail programs and Windows editors do to a text.
		"Windows line ends": {strings.ReplaceAll(text(Target{S3: &s3}, ""), "\n", "\r\n"), Target{S3: &s3}},
		"indented":          {strings.ReplaceAll(text(folder, ""), "\n", "\n  "), folder},
		"quoted":            {strings.ReplaceAll(text(folder, ""), "\n", "\n> "), folder},
	} {
		got, err := ReadKit(test.text)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got.ID != someID || got.key.Reveal() != key.Reveal() || !reflect.DeepEqual(got.Target, test.want) {
			t.Errorf("%s: got repository %s at %+v, want %+v", name, got.ID, got.Target, test.want)
		}
		if s := fmt.Sprintf("%v %+v %#v", got, got, got); strings.Contains(s, key.Reveal()) {
			t.Errorf("%s: the key can end up in a message", name)
		}
	}
}

func TestReadKitRefusesAnythingElse(t *testing.T) {
	key, err := recoverykey.Generate()
	if err != nil {
		t.Fatal(err)
	}
	good := kitText(Repository{Name: "disk", ID: someID, Target: Target{Path: "/mnt/disk"}}, secrets{RecoveryKey: key.Reveal()})
	other, err := recoverykey.Generate()
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"nothing":      "",
		"another file": "Dear diary",
		"no key":       strings.Replace(good, "Recovery key:", "", 1),
		"no ID":        strings.Replace(good, "Repository ID:", "", 1),
		"no location":  strings.Replace(good, "Location:", "", 1),
		"half a key":   strings.Replace(good, key.Reveal(), key.Reveal()[:19], 1),
		// Which of the two is meant?
		"two kits": good + strings.ReplaceAll(good, key.Reveal(), other.Reveal()),
	} {
		_, err := ReadKit(text)
		if err == nil {
			t.Errorf("%s was accepted as a kit", name)
		} else if strings.Contains(err.Error(), key.Reveal()[:9]) {
			t.Errorf("%s: the message has the key in it", name)
		}
	}
}

// files returns every file in a folder with what is in it.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		found[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestRestoreWithOnlyTheKit(t *testing.T) {
	ctx := context.Background()
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "sub", "f.txt"), "from the kit")
	if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{src}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunJob(ctx, "j"); err != nil {
		t.Fatal(err)
	}
	made, err := a.RecoveryKit("disk")
	if err != nil {
		t.Fatal(err)
	}
	kit, err := ReadKit(made.Text)
	if err != nil {
		t.Fatal(err)
	}
	target := kit.Target
	before := files(t, target.Path)

	var id string
	dest := t.TempDir()
	err = kit.Use(ctx, target, Credentials{}, func(r *repo.Repo) error {
		list, err := r.Backups(ctx)
		if err != nil || len(list) != 1 {
			return fmt.Errorf("backups = %+v, %w", list, err)
		}
		if _, err := r.Backup(ctx, dest, repo.BackupOptions{}); err == nil {
			t.Error("a kit gave access to more than restoring")
		}
		id = list[0].ID
		return r.Restore(ctx, id, dest, repo.RestoreOptions{})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "sub", "f.txt")); err != nil || string(got) != "from the kit" {
		t.Errorf("restored %q, %v", got, err)
	}
	// It may be the only copy left.
	if after := files(t, target.Path); !maps.Equal(before, after) {
		t.Errorf("restoring changed the repository: it had %d files and now has %d", len(before), len(after))
	}
	if left := files(t, temp); len(left) != 0 {
		t.Errorf("%d files with details of the repository were left in the temporary folder", len(left))
	}

	failed := errors.New("failed")
	if err := kit.Use(ctx, target, Credentials{}, func(*repo.Repo) error { return failed }); !errors.Is(err, failed) {
		t.Errorf("Use = %v, want the error of what it ran", err)
	}

	addRepository(t, a, "other")
	other := a.Status().repository("other").Target
	unused := func(*repo.Repo) error { t.Error("the wrong repository was used"); return nil }
	if err := kit.Use(ctx, other, Credentials{}, unused); !errors.Is(err, repo.ErrWrongRepository) {
		t.Errorf("Use with another repository = %v, want ErrWrongRepository", err)
	}
	if err := kit.Use(ctx, Target{Path: filepath.Join(temp, "gone")}, Credentials{}, unused); !errors.Is(err, repo.ErrTargetMissing) {
		t.Errorf("Use without the disk = %v, want ErrTargetMissing", err)
	}
}
