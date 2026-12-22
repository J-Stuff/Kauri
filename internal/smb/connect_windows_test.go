// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package smb_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/recoverykey"
	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/smb"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const serviceName = "kauri-smb-test"

// job is what the test asks the service to do, passed in a file.
type job struct {
	Share, User, Password string
	Dir                   string // local folder for the source, state and result
	Do                    string // backUp, leaveLogin or tryWrongPassword
}

type result struct {
	Account   string // SID the service ran as
	FileOwner string // SID that owns a file it made on the share
	Logout    string // when the share could no longer be used
	Err       string
}

// TestMain also runs as the service: Windows starts this same program.
func TestMain(m *testing.M) {
	if isService, err := svc.IsWindowsService(); err == nil && isService {
		if err := svc.Run(serviceName, service{jobFile: os.Args[len(os.Args)-1]}); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type service struct{ jobFile string }

func (s service) Execute(_ []string, _ <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.Running}
	var j job
	data, err := os.ReadFile(s.jobFile)
	if err == nil {
		err = json.Unmarshal(data, &j)
	}
	if err != nil {
		return false, 1
	}
	var r result
	switch j.Do {
	case "backUp":
		err = useShare(j, &r)
	case "leaveLogin":
		err = smb.Connect(j.Share, j.User, j.Password)
	case "tryWrongPassword":
		err = tryWrongPassword(j)
	default:
		err = fmt.Errorf("unknown job %q", j.Do)
	}
	if err != nil {
		r.Err = err.Error()
	}
	data, err = json.Marshal(r)
	if err == nil {
		// Renamed into place, so the test never reads half of it.
		partial := filepath.Join(j.Dir, "result.partial")
		err = errors.Join(os.WriteFile(partial, data, 0o600), os.Rename(partial, filepath.Join(j.Dir, "result.json")))
	}
	if err != nil {
		return false, 2
	}
	return false, 0
}

// tryWrongPassword reports an error unless Windows checked the password and
// refused it. Any other refusal says nothing about the password.
func tryWrongPassword(j job) error {
	err := smb.Connect(j.Share, j.User, j.Password+"x")
	if err == nil {
		return errors.New("a wrong password was accepted")
	}
	if !errors.Is(err, windows.ERROR_LOGON_FAILURE) && !errors.Is(err, windows.ERROR_INVALID_PASSWORD) {
		return fmt.Errorf("a wrong password was refused for another reason: %w", err)
	}
	return nil
}

func useShare(j job, r *result) error {
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	r.Account = me.User.Sid.String()

	if err := tryWrongPassword(j); err != nil {
		return err
	}
	if err := smb.Connect(j.Share, j.User, j.Password); err != nil {
		return err
	}

	target := filepath.Join(j.Share, fmt.Sprintf("kauri-%d", time.Now().UnixNano()))
	if err := os.Mkdir(target, 0o700); err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	r.FileOwner = owner.String()

	if err := backUpAndRestore(j, target); err != nil {
		return err
	}

	if err := smb.Disconnect(j.Share); err != nil {
		return err
	}
	r.Logout, err = waitForLogout(target)
	return err
}

// waitForLogout returns once a folder on the share can't be seen or written to.
// Each try can keep a connection alive, so the waits get longer.
func waitForLogout(target string) (string, error) {
	log := ""
	start := time.Now()
	for i, wait := range []time.Duration{0, 1, 2, 4, 8, 15, 30} {
		time.Sleep(wait * time.Second)
		_, seen := os.Stat(target)
		written := os.Mkdir(filepath.Join(target, fmt.Sprintf("after-logout-%d", i)), 0o700)
		log += fmt.Sprintf("after %v: seeing it: %v; writing to it: %v\n", time.Since(start).Round(time.Millisecond), seen, written)
		if seen != nil && written != nil {
			return log, nil
		}
	}
	connections, err := exec.Command("powershell", "-NoProfile", "-Command",
		"net use; Get-SmbConnection | Format-List ServerName, ShareName, UserName, Credential, NumOpens").CombinedOutput()
	return log, fmt.Errorf("the share can still be used after logging out:\n%s\n%s\n%v", log, connections, err)
}

func backUpAndRestore(j job, target string) error {
	ctx := context.Background()
	key, err := recoverykey.Generate()
	if err != nil {
		return err
	}
	cfg := repo.Config{Path: target, StateDir: filepath.Join(j.Dir, "state")}
	id, err := repo.Create(ctx, cfg, key)
	if err != nil {
		return fmt.Errorf("Create: %w", err)
	}
	opened, err := repo.Open(ctx, cfg, id, key)
	if err != nil {
		return fmt.Errorf("Open: %w", err)
	}
	defer opened.Close(ctx)
	b, err := opened.Backup(ctx, filepath.Join(j.Dir, "source"), repo.BackupOptions{})
	if err != nil {
		return fmt.Errorf("Backup: %w", err)
	}
	if err := opened.Restore(ctx, b.ID, filepath.Join(j.Dir, "restored"), repo.RestoreOptions{}); err != nil {
		return fmt.Errorf("Restore: %w", err)
	}
	return nil
}

// The backup service runs as LocalSystem, which has no login of its own on a
// file server. This needs administrator rights and a share that only the given
// user can open.
func TestLocalSystemServiceBacksUpToShare(t *testing.T) {
	j := newJob(t, "backUp")
	const content = "over the network"
	if err := os.Mkdir(filepath.Join(j.Dir, "source"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(j.Dir, "source", "f.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	r := runService(t, j)
	t.Logf("logging out:\n%s", r.Logout)
	const localSystem = "S-1-5-18"
	if r.Account != localSystem {
		t.Errorf("the service ran as %s, want LocalSystem", r.Account)
	}
	user, _, _, err := windows.LookupSID("", j.User)
	if err != nil {
		t.Fatal(err)
	}
	if r.FileOwner != user.String() {
		t.Errorf("files on the share belong to %s, want %s", r.FileOwner, user)
	}
	got, err := os.ReadFile(filepath.Join(j.Dir, "restored", "f.txt"))
	if err != nil || string(got) != content {
		t.Errorf("restored %q, %v", got, err)
	}
}

// A login outlives the service that made it. It must not hide that the password
// has since changed or was typed wrong.
func TestLocalSystemServiceIgnoresOldLogin(t *testing.T) {
	runService(t, newJob(t, "leaveLogin"))
	runService(t, newJob(t, "tryWrongPassword"))
}

func newJob(t *testing.T, do string) job {
	t.Helper()
	j := job{
		Share:    os.Getenv("KAURI_TEST_SMB_SHARE"),
		User:     os.Getenv("KAURI_TEST_SMB_USER"),
		Password: os.Getenv("KAURI_TEST_SMB_PASSWORD"),
		Dir:      t.TempDir(),
		Do:       do,
	}
	if j.Share == "" {
		t.Skip("KAURI_TEST_SMB_SHARE is not set")
	}
	return j
}

// runService runs the job as a LocalSystem service and fails the test if the
// job fails.
func runService(t *testing.T, j job) result {
	t.Helper()
	data, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	jobFile := filepath.Join(j.Dir, "job.json")
	if err := os.WriteFile(jobFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect()
	// With no account named, Windows uses LocalSystem.
	s, err := m.CreateService(serviceName, exe, mgr.Config{StartType: mgr.StartManual}, jobFile)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer s.Delete()
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
		status, err := s.Query()
		if err != nil {
			t.Fatal(err)
		}
		if status.State == svc.Stopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the service didn't finish")
		}
	}
	data, err = os.ReadFile(filepath.Join(j.Dir, "result.json"))
	if err != nil {
		t.Fatalf("the service left no result: %v", err)
	}
	var r result
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if r.Err != "" {
		t.Fatalf("in the service, doing %s: %s", j.Do, r.Err)
	}
	return r
}
