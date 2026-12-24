// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package elevate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/j-stuff/kauri/internal/privatedir"
)

// Windows doesn't connect an elevated program's standard input and output to the
// program that asked for it, so the two use a named pipe. Any program can make a
// pipe or connect to one, so each end checks the other: only an administrator can
// have made the pipe, and only the window's process may use it. The name can't be
// a path, which could lead to another computer.
var channelPattern = regexp.MustCompile(`^([1-9][0-9]{0,9})-([0-9a-f]{32})$`)

func pipeName(id string) string { return `\\.\pipe\kauri-window-` + id }

// connectAccess lets a client read, write and see the owner, but not make another
// end of the pipe.
const connectAccess = (windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE) &^ windows.FILE_APPEND_DATA

// acceptWindow makes the pipe and waits for the window to connect.
func acceptWindow(channel string) (net.Conn, error) {
	m := channelPattern.FindStringSubmatch(channel)
	if m == nil {
		return nil, fmt.Errorf("can't reach the window at %q", channel)
	}
	pid, err := strconv.ParseUint(m[1], 10, 32)
	if err != nil {
		return nil, err
	}
	// Everyone who is logged in at this computer (IU) can connect. The window can
	// belong to someone else than the administrator who approved the command.
	l, err := winio.ListenPipe(pipeName(m[2]), &winio.PipeConfig{
		SecurityDescriptor: fmt.Sprintf("O:BAD:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;%#x;;;IU)", connectAccess),
	})
	if err != nil {
		return nil, err
	}
	defer l.Close()
	late := time.AfterFunc(30*time.Second, func() { l.Close() })
	defer late.Stop()
	for {
		conn, err := l.Accept()
		if err != nil {
			return nil, fmt.Errorf("Kauri's window didn't connect: %w", err)
		}
		var client uint32
		pipe, ok := conn.(interface{ Fd() uintptr })
		if ok && windows.GetNamedPipeClientProcessId(windows.Handle(pipe.Fd()), &client) == nil && uint64(client) == pid {
			return conn, nil
		}
		conn.Close()
	}
}

type elevated struct {
	net.Conn
	process windows.Handle
}

func (r Runner) start(ctx context.Context, args []string) (process, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	name := hex.EncodeToString(id)
	verb := "runas"
	if r.Plain {
		verb = "open"
	}
	h, err := shellExecute(verb, r.Program, append(args, fmt.Sprintf("%s%d-%s", Flag, os.Getpid(), name)))
	if errors.Is(err, windows.ERROR_CANCELLED) {
		return nil, ErrDeclined
	}
	if err != nil {
		return nil, fmt.Errorf("couldn't start %s: %w", r.Program, err)
	}
	conn, err := dialCommand(ctx, name, h)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	return &elevated{conn, h}, nil
}

// dialCommand connects to the pipe that the command makes when it starts.
func dialCommand(ctx context.Context, name string, process windows.Handle) (net.Conn, error) {
	for {
		conn, err := winio.DialPipeAccess(ctx, pipeName(name), connectAccess)
		if err == nil {
			pipe, ok := conn.(interface{ Fd() uintptr })
			if !ok {
				conn.Close()
				return nil, errors.New("can't tell who the command's pipe belongs to")
			}
			if err := privatedir.CheckOwner(windows.Handle(pipe.Fd()), windows.SE_KERNEL_OBJECT); err != nil {
				conn.Close()
				return nil, fmt.Errorf("something else is using the command's pipe: it %w", err)
			}
			return conn, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		switch event, err := windows.WaitForSingleObject(process, 50); {
		case err != nil:
			return nil, err
		case event == windows.WAIT_OBJECT_0:
			return nil, errors.New("the kauri command stopped without saying why; is it the same version as this window?")
		}
	}
}

// Abandon does nothing: the command has already been approved when there is a
// process.
func (e *elevated) Abandon() {}

func (e *elevated) Wait() error {
	defer windows.CloseHandle(e.process) //nolint:errcheck // only waited for
	// It has said all it had to say, or is gone.
	e.Close()
	_, err := windows.WaitForSingleObject(e.process, windows.INFINITE)
	return err
}

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	size          uint32
	mask          uint32
	window        windows.Handle
	verb          *uint16
	file          *uint16
	parameters    *uint16
	directory     *uint16
	show          int32
	instance      windows.Handle
	idList        uintptr
	class         *uint16
	classKey      windows.Handle
	hotKey        uint32
	iconOrMonitor windows.Handle
	process       windows.Handle
}

var procShellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// shellExecute starts a program, without a console window. Despite its name no
// shell reads the arguments. "runas" makes Windows show the UAC prompt.
func shellExecute(verb, program string, args []string) (windows.Handle, error) {
	const (
		noCloseProcess = 0x40  // SEE_MASK_NOCLOSEPROCESS
		noAsync        = 0x100 // SEE_MASK_NOASYNC: this thread doesn't handle messages
		noUI           = 0x400 // SEE_MASK_FLAG_NO_UI: the window shows errors itself
	)
	info := shellExecuteInfo{mask: noCloseProcess | noAsync | noUI, show: windows.SW_HIDE}
	info.size = uint32(unsafe.Sizeof(info))
	for _, s := range []struct {
		to   **uint16
		text string
	}{
		{&info.verb, verb},
		{&info.file, program},
		{&info.parameters, windows.ComposeCommandLine(args)},
		{&info.directory, filepath.Dir(program)},
	} {
		var err error
		if *s.to, err = windows.UTF16PtrFromString(s.text); err != nil {
			return 0, err
		}
	}
	// Windows asks for COM, which belongs to a thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err == nil {
		defer windows.CoUninitialize()
	}
	if ok, _, err := procShellExecuteEx.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		return 0, err
	}
	if info.process == 0 {
		return 0, errors.New("windows didn't say which process it started")
	}
	return info.process, nil
}
