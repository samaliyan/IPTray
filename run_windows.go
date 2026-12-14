//go:build windows

package main

// runHidden runs a system tool (tzutil, PowerShell) without a window, with a
// time limit, inside a job object that is killed when IPTray ends: a change
// can never hang IPTray, and a killed IPTray leaves no tool running that
// could change a setting after its restore.

import (
	"context"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	childJobOnce sync.Once
	childJob     windows.Handle
)

func childJobHandle() windows.Handle {
	childJobOnce.Do(func() {
		j, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			return
		}
		var li windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		li.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, err := windows.SetInformationJobObject(j, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&li)), uint32(unsafe.Sizeof(li))); err != nil {
			windows.CloseHandle(j)
			return
		}
		childJob = j // never closed: closing it is what kills the children
	})
	return childJob
}

// runHidden returns the combined output.
func runHidden(timeout time.Duration, exe string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	cmd.WaitDelay = 2 * time.Second // never wait for pipes a grandchild holds
	var out limitedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if j := childJobHandle(); j != 0 {
		if h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
			windows.AssignProcessToJobObject(j, h)
			windows.CloseHandle(h)
		}
	}
	err := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		err = errTimeout(timeout)
	}
	return out.Bytes(), err
}

type errTimeout time.Duration

func (e errTimeout) Error() string {
	return "no answer after " + time.Duration(e).String()
}

// limitedBuffer keeps the first 4 KB of output (only a message is shown).
type limitedBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := 4096 - len(l.b); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		l.b = append(l.b, p[:room]...)
	}
	return len(p), nil
}

func (l *limitedBuffer) Bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]byte(nil), l.b...)
}
