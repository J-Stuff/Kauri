// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package elevate

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// These tests need an administrator, as the command that makes the pipe does.

func accept(channel string) chan error {
	done := make(chan error, 1)
	go func() {
		conn, err := acceptWindow(channel)
		if err == nil {
			_, err = conn.Write([]byte("hello"))
			conn.Close()
		}
		done <- err
	}()
	return done
}

func TestPipe(t *testing.T) {
	id := strings.Repeat("a1", 16)
	done := accept(fmt.Sprintf("%d-%s", os.Getpid(), id))
	conn, err := dialCommand(context.Background(), id, windows.CurrentProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	b := make([]byte, 5)
	if _, err := conn.Read(b); err != nil || string(b) != "hello" {
		t.Errorf("read %q, %v", b, err)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestPipeRefusesAnotherProgram(t *testing.T) {
	id := strings.Repeat("b2", 16)
	done := accept(fmt.Sprintf("%d-%s", os.Getpid()+1, id))
	conn, err := dialCommand(context.Background(), id, windows.CurrentProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if n, err := conn.Read(make([]byte, 5)); err == nil {
		t.Errorf("another program got %d bytes", n)
	}
	select {
	case err := <-done:
		t.Errorf("the command stopped waiting for its window: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
}

// The window sends passwords, so it must know who made the pipe.
func TestPipeOfSomeoneElse(t *testing.T) {
	id := strings.Repeat("c3", 16)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	l, err := winio.ListenPipe(pipeName(id), &winio.PipeConfig{SecurityDescriptor: "O:" + user.User.Sid.String() + "D:P(A;;GA;;;WD)"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		if conn, err := l.Accept(); err == nil {
			defer conn.Close()
		}
	}()
	if conn, err := dialCommand(context.Background(), id, windows.CurrentProcess()); err == nil {
		conn.Close()
		t.Error("connected to a pipe that isn't an administrator's")
	}
}

func TestShellExecutePassesArguments(t *testing.T) {
	out := t.TempDir() + `\out file.txt`
	h, err := shellExecute("open", os.Args[0], []string{"-test.run=^TestPrintArguments$", "--", out, `a "b" c\`, "", "%PATH%", "&|<>^"})
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h) //nolint:errcheck // only waited for
	if _, err := windows.WaitForSingleObject(h, 60_000); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if want := fmt.Sprintf("%q", []string{`a "b" c\`, "", "%PATH%", "&|<>^"}); err != nil || string(got) != want {
		t.Errorf("got %s, %v, want %s", got, err, want)
	}
}

// TestPrintArguments is the program that TestShellExecutePassesArguments starts.
func TestPrintArguments(t *testing.T) {
	for i, arg := range os.Args {
		if arg == "--" {
			if err := os.WriteFile(os.Args[i+1], fmt.Appendf(nil, "%q", os.Args[i+2:]), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
