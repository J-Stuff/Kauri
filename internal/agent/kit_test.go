// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// kitCommands returns the commands a kit tells people to type.
func kitCommands(kit string) []string {
	var list []string
	for line := range strings.Lines(kit) {
		if cmd := strings.TrimSpace(line); strings.HasPrefix(cmd, "kopia ") {
			list = append(list, cmd)
		}
	}
	return list
}

// TestRecoveryKitWorksWithStockKopia types what the kit says into a shell. If it
// fails, people who have lost their computer can't follow their kit. Set
// KAURI_STOCK_KOPIA to the official tool's path to run it.
func TestRecoveryKitWorksWithStockKopia(t *testing.T) {
	tool := os.Getenv("KAURI_STOCK_KOPIA")
	if tool == "" {
		t.Skip("KAURI_STOCK_KOPIA is not set")
	}
	ctx := context.Background()
	a := newAgent(t, t.TempDir())
	target := filepath.Join(t.TempDir(), "it's a disk") // a name that needs quoting
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	kit, err := a.CreateRepository(ctx, "disk", Target{Path: target}, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	key := keyIn(t, kit.Text)
	if err := a.ConfirmRepository("disk", group(key, kit.ConfirmGroup)); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "f.txt"), "from the kit")
	if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{src}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunJob(ctx, "j"); err != nil {
		t.Fatal(err)
	}

	state, dest := t.TempDir(), filepath.Join(t.TempDir(), "restored")
	shell := func(line string) string {
		t.Helper()
		cmd := exec.Command("sh", "-c", line)
		if runtime.GOOS == "windows" {
			cmd = exec.Command("powershell", "-NoProfile", "-Command", line)
		}
		cmd.Env = append(os.Environ(),
			"PATH="+filepath.Dir(tool)+string(os.PathListSeparator)+os.Getenv("PATH"),
			"KOPIA_PASSWORD="+key, // typed at a prompt in real life
			"KOPIA_CHECK_FOR_UPDATES=false",
			"KOPIA_CONFIG_PATH="+filepath.Join(state, "kopia.config"),
			"KOPIA_LOG_DIR="+filepath.Join(state, "logs"),
			"KOPIA_CACHE_DIRECTORY="+filepath.Join(state, "cache"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", line, err, out)
		}
		return string(out)
	}
	commands := kitCommands(kit.Text)
	if len(commands) != 3 {
		t.Fatalf("the kit has %d commands, want connect, list and restore:\n%s", len(commands), kit.Text)
	}
	shell(commands[0])
	id := regexp.MustCompile(`\bk[0-9a-f]{32}\b`).FindString(shell(commands[1]))
	if id == "" {
		t.Fatal("no backup ID in the list")
	}
	shell(strings.NewReplacer("BACKUP-ID", id, "FOLDER", dest).Replace(commands[2]))
	if got, err := os.ReadFile(filepath.Join(dest, "f.txt")); err != nil || string(got) != "from the kit" {
		t.Errorf("restored %q, %v", got, err)
	}
}

func TestRecoveryKitForS3(t *testing.T) {
	r := Repository{Name: "cloud", ID: "abc123", Target: Target{S3: &S3Target{
		Endpoint: "https://s3.example.com:9000/", Bucket: "b", Prefix: "/backups/laptop/", Region: "eu-1", RootCA: "PEM",
	}}}
	const key = "H7KM-2QXV-9RTW-ZP4N-S8JY-G3VK-M6WT-JJTJ"
	text := kitText(r, secrets{RecoveryKey: key, Credentials: Credentials{S3AccessKey: "AKIDEXAMPLE", S3SecretKey: "hunter2"}})
	for _, want := range []string{
		key, "abc123",
		// Without the final slash, kopia finds nothing.
		"--endpoint=s3.example.com:9000 --bucket=b --prefix=backups/laptop/ --region=eu-1 --root-ca-pem-path=",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the kit doesn't have %q in it:\n%s", want, text)
		}
	}
	// The kit gets printed and stored; these can be replaced if lost.
	for _, secret := range []string{"AKIDEXAMPLE", "hunter2"} {
		if strings.Contains(text, secret) {
			t.Error("the kit shows the S3 credentials")
		}
	}
}

func TestQuote(t *testing.T) {
	for _, tc := range []struct {
		windows  bool
		in, want string
	}{
		{false, "/mnt/backup", "/mnt/backup"},
		{false, "/mnt/it's $HOME", `'/mnt/it'\''s $HOME'`},
		{true, `D:\backup`, `"D:\backup"`},
		{true, `E:\`, `"E:\\"`}, // a single backslash would swallow the quote
	} {
		if got := quoteFor(tc.windows, tc.in); got != tc.want {
			t.Errorf("quoteFor(%v, %s) = %s, want %s", tc.windows, tc.in, got, tc.want)
		}
	}
}

func TestRecoveryKitForAFileShare(t *testing.T) {
	r := Repository{Name: "nas", ID: "abc123", Target: Target{Path: `\\nas\backup\kauri\laptop`}}
	text := kitText(r, secrets{RecoveryKey: "KEY", Credentials: Credentials{SMBUser: "NAS/me", SMBPassword: "hunter2"}})
	share := quoteFor(runtime.GOOS == "windows", `\\nas\backup`)
	for _, want := range []string{"password of NAS/me", "net use " + share + " * /user:NAS/me\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("the kit doesn't have %q in it:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hunter2") {
		t.Error("the kit shows the password")
	}
}
