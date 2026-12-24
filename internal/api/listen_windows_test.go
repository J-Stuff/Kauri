// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package api

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func testAddress(t *testing.T) string {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("not running as an administrator")
	}
	return fmt.Sprintf(`\\.\pipe\kauri-test-%d-%s`, os.Getpid(), t.Name())
}

func TestPipePermissions(t *testing.T) {
	address := testAddress(t)
	serve(t, address)
	conn, err := winio.DialPipe(address, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sd, err := windows.GetSecurityInfo(windows.Handle(conn.(interface{ Fd() uintptr }).Fd()),
		windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	// Only SYSTEM and administrators.
	if got := sd.String(); !strings.HasPrefix(got, "O:BA") || strings.Count(got, "(A;") != 2 ||
		!strings.Contains(got, ";;;SY)") || !strings.Contains(got, ";;;BA)") {
		t.Errorf("the pipe's permissions are %s", got)
	}
}

// While the service is stopped, any program could take its pipe's name and
// wait to be sent a recovery key.
func TestClientRefusesAnImpostor(t *testing.T) {
	address := testAddress(t)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	l, err := winio.ListenPipe(address, &winio.PipeConfig{SecurityDescriptor: "O:" + user.User.Sid.String() + "D:P(A;;GA;;;WD)"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	read := make(chan int, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			read <- 0
			return
		}
		defer conn.Close()
		n, _ := conn.Read(make([]byte, 1024))
		read <- n
	}()
	if _, err := GetStatus.Call(context.Background(), NewClient(address), None{}); err == nil || !strings.Contains(err.Error(), "belongs to") {
		t.Errorf("got %v, want an error about the pipe's owner", err)
	}
	// The client may have hung up before go-winio saw it, which then waits for the
	// next one. Had it sent anything, it would have waited until that was read.
	l.Close()
	if n := <-read; n != 0 {
		t.Errorf("the client sent %d bytes", n)
	}
}
