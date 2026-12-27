package daemon

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func sessionCommand(req Request) (*exec.Cmd, string, error) {
	env := req.Env
	if !req.CallerEnv {
		env = append(append(os.Environ(), "TERM=xterm-256color"), req.Env...)
	}
	command := req.Command
	if command == "" {
		command = os.Getenv("SHELL")
		if req.CallerEnv {
			command = environmentValue(env, "SHELL")
		}
		if command == "" {
			command = "/bin/sh"
		}
	}

	var cmd *exec.Cmd
	switch {
	case strings.Contains(command, " "):
		cmd = exec.Command("/bin/sh", "-c", command) // #nosec G702 -- executing user commands is the core feature
	case req.CallerEnv && !strings.ContainsRune(command, '/'):
		path, err := findExecutable(command, req.Cwd, environmentValue(env, "PATH"))
		if err != nil {
			return nil, "", err
		}
		cmd = exec.Command(path) // #nosec G702 -- executing user commands is the core feature
	default:
		cmd = exec.Command(command) // #nosec G702 -- executing user commands is the core feature
	}
	cmd.Env = env
	cmd.Dir = req.Cwd
	return cmd, command, nil
}

func environmentValue(env []string, name string) string {
	for index := len(env) - 1; index >= 0; index-- {
		key, value, _ := strings.Cut(env[index], "=")
		if key == name {
			return value
		}
	}
	return ""
}

func findExecutable(command, cwd, path string) (string, error) {
	for _, directory := range filepath.SplitList(path) {
		candidate := filepath.Join(directory, command)
		resolved := candidate
		if !filepath.IsAbs(candidate) {
			resolved = filepath.Join(cwd, candidate)
		}
		info, err := os.Stat(resolved) // #nosec G703 -- search the caller-provided PATH for the requested executable
		if err == nil && info.Mode().IsRegular() && unix.Access(resolved, unix.X_OK) == nil {
			if !filepath.IsAbs(candidate) {
				return "", fmt.Errorf("find executable %q: %w", command, exec.ErrDot)
			}
			return candidate, nil
		}
	}
	return "", fmt.Errorf("find executable %q: %w", command, exec.ErrNotFound)
}

func abortProcess(cmd *exec.Cmd) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
}

func (s *Server) terminateLocked(h *sessionHandle) {
	if h.process == nil || h.terminationDone != nil {
		return
	}
	done := make(chan struct{})
	h.terminationDone = done
	_ = syscall.Kill(-h.pid, syscall.SIGTERM)
	go func() {
		time.Sleep(KillGracePeriod / 2)
		// Interactive shells can ignore TERM and pass HUP to their jobs.
		_ = syscall.Kill(-h.pid, syscall.SIGHUP)
		time.Sleep(KillGracePeriod / 2)
		_ = syscall.Kill(-h.pid, syscall.SIGKILL)
		close(done)
	}()
}

func (s *Server) reap(h *sessionHandle) (*int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.terminationDone != nil {
		select {
		case <-h.terminationDone:
		default:
			return nil, false
		}
	}
	var status syscall.WaitStatus
	// Keep the leader unreaped while a group signal is pending, so its PID cannot be reused.
	pid, err := syscall.Wait4(h.pid, &status, syscall.WNOHANG, nil)
	if err == syscall.EINTR || (pid == 0 && err == nil) {
		return nil, false
	}
	_ = h.process.Release()
	h.process = nil
	if err != nil {
		log.Printf("wait for session %q: %v", h.name, err)
		return nil, true
	}
	code := status.ExitStatus()
	if status.Signaled() {
		code = 128 + int(status.Signal())
	}
	return &code, true
}
