package daemon

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

var ErrDaemonRunning = errors.New("shelli daemon is already running")

func runtimeDirectory(path string, create bool) error {
	if create {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create runtime directory %q: %w", path, err)
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect runtime directory %q: %w", path, err)
	}
	if !info.IsDir() || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return fmt.Errorf("runtime directory %q must be a real directory owned by the current user", path)
	}
	if info.Mode().Perm()&0077 != 0 {
		directory, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			return fmt.Errorf("open runtime directory %q: %w", path, err)
		}
		defer directory.Close()
		current, err := directory.Stat()
		if err != nil || !os.SameFile(info, current) {
			return fmt.Errorf("runtime directory %q changed while opening", path)
		}
		if err := directory.Chmod(0700); err != nil {
			return fmt.Errorf("restrict runtime directory %q: %w", path, err)
		}
	}
	return nil
}

func ownedSocket(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSocket == 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return nil, fmt.Errorf("daemon socket %q must be a socket owned by the current user", path)
	}
	return info, nil
}

func (s *Server) listen() (net.Listener, error) {
	if err := runtimeDirectory(s.socketDir, true); err != nil {
		return nil, err
	}
	lock, err := openSessionFile(filepath.Join(s.socketDir, "daemon.lock"), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, fmt.Errorf("open daemon lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrDaemonRunning
		}
		return nil, fmt.Errorf("lock daemon: %w", err)
	}
	defer func() {
		if s.lock == nil {
			lock.Close()
		}
	}()

	socketPath := s.socketPath()
	if info, err := ownedSocket(socketPath); err == nil {
		// Older daemons do not hold the lock.
		if _, err := NewClientWithSocketPath(socketPath).send(Request{Action: "ping"}); err == nil {
			return nil, ErrDaemonRunning
		} else if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("probe daemon socket %q: %w", socketPath, err)
		}
		current, err := ownedSocket(socketPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if current != nil {
			if !os.SameFile(info, current) {
				return nil, fmt.Errorf("daemon socket %q changed during startup", socketPath)
			}
			if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("remove stale daemon socket: %w", err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect daemon socket: %w", err)
	}

	if s.fileStorage {
		dir := s.dataDir
		if dir == "" {
			dir = filepath.Join(s.socketDir, "data")
			if err := runtimeDirectory(dir, true); err != nil {
				return nil, err
			}
		}
		storage, err := NewFileStorage(dir)
		if err != nil {
			return nil, err
		}
		s.storage = storage
	}
	if err := s.recoverSessions(); err != nil {
		return nil, fmt.Errorf("recover sessions: %w", err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	listener.SetUnlinkOnClose(false)
	info, err := ownedSocket(socketPath)
	if err != nil {
		listener.Close()
		return nil, fmt.Errorf("inspect bound daemon socket: %w", err)
	}
	s.socketInfo = info
	s.lock = lock
	return listener, nil
}
