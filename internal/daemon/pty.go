package daemon

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// A busy program may drain a large paste slowly, but the client gives up at ClientDeadline.
var ptyWriteTimeout = 20 * time.Second

type terminalReplies chan []byte

func (replies terminalReplies) Write(data []byte) (int, error) {
	select {
	case replies <- bytes.Clone(data):
	default:
		// A child that does not read replies must not stall output capture.
	}
	return len(data), nil
}

type ptyHandle struct {
	file    *os.File
	writing chan struct{}
}

func newPTYHandle(original *os.File) (*ptyHandle, error) {
	defer original.Close()
	// The PTY library uses blocking descriptors. Go's deadlines require a pollable file.
	fd, err := unix.FcntlInt(original.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	file := os.NewFile(uintptr(fd), original.Name())
	if err := file.SetDeadline(time.Time{}); err != nil {
		file.Close()
		return nil, err
	}
	return &ptyHandle{file: file, writing: make(chan struct{}, 1)}, nil
}

func (p *ptyHandle) Write(data []byte) (int, error) {
	return p.write(data, nil)
}

func (p *ptyHandle) write(data []byte, before func() error) (int, error) {
	deadline := time.Now().Add(ptyWriteTimeout)
	timer := time.NewTimer(ptyWriteTimeout)
	defer timer.Stop()
	select {
	case p.writing <- struct{}{}:
		defer func() { <-p.writing }()
	case <-timer.C:
		return 0, os.ErrDeadlineExceeded
	}
	if before != nil {
		if err := before(); err != nil {
			return 0, err
		}
	}
	if err := p.file.SetWriteDeadline(deadline); err != nil {
		return 0, err
	}
	return p.file.Write(data)
}

func (p *ptyHandle) resize(cols, rows int) error {
	return p.withDescriptor(func(fd int) error {
		size := unix.Winsize{Col: clampUint16(cols), Row: clampUint16(rows)}
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &size)
	})
}

func (p *ptyHandle) columns() (int, error) {
	var cols int
	err := p.withDescriptor(func(fd int) error {
		size, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
		if err == nil {
			cols = int(size.Col)
		}
		return err
	})
	return cols, err
}

func (p *ptyHandle) withDescriptor(fn func(int) error) error {
	connection, err := p.file.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	if err := connection.Control(func(fd uintptr) { ioctlErr = fn(int(fd)) }); err != nil {
		return err
	}
	return ioctlErr
}

func startPTY(command *exec.Cmd, cols, rows int) (*ptyHandle, error) {
	file, err := pty.StartWithSize(command, &pty.Winsize{Cols: clampUint16(cols), Rows: clampUint16(rows)})
	if err != nil {
		return nil, err
	}
	handle, err := newPTYHandle(file)
	if err != nil {
		abortProcess(command)
		return nil, fmt.Errorf("configure PTY: %w", err)
	}
	return handle, nil
}
