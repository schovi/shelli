package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestParallelAutoStart(t *testing.T) {
	dir := socketTestDir(t)
	binary := filepath.Join(dir, "shelli")
	build := exec.Command("go", "build", "-o", binary, "../..")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}
	context, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(context, binary, args...)
		cmd.Env = append(os.Environ(), "TMPDIR="+dir)
		return cmd
	}
	t.Cleanup(func() {
		processes, err := exec.Command("ps", "-ax", "-o", "pid=", "-o", "command=").Output()
		if err != nil {
			t.Error(err)
			return
		}
		for _, line := range strings.Split(string(processes), "\n") {
			pidText, command, _ := strings.Cut(strings.TrimSpace(line), " ")
			if strings.HasPrefix(strings.TrimSpace(command), binary+" daemon") {
				pid, err := strconv.Atoi(pidText)
				if err == nil && pid > 0 {
					_ = syscall.Kill(pid, syscall.SIGTERM)
				}
			}
		}
		socket := filepath.Join(dir, fmt.Sprintf("shelli-%d", os.Getuid()), "shelli.sock")
		for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
			if _, err := os.Lstat(socket); os.IsNotExist(err) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("daemon did not remove its test socket")
	})
	const count = 12
	var clients sync.WaitGroup
	for index := range count {
		clients.Go(func() {
			if output, err := run("create", fmt.Sprintf("session-%d", index), "--cmd", "sh").CombinedOutput(); err != nil {
				t.Errorf("create: %v\n%s", err, output)
			}
		})
	}
	clients.Wait()
	output, err := run("list", "--json").Output()
	var sessions []SessionInfo
	if err != nil || json.Unmarshal(output, &sessions) != nil || len(sessions) != count {
		t.Fatalf("want %d sessions, got %v\n%s", count, err, output)
	}

	t.Setenv("SHELLI_CONTEXT_TEST", "caller")
	childDir := filepath.Join(dir, "child")
	if err := os.Mkdir(childDir, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s:%s:%s\\n' \"$PWD\" \"$SHELLI_CONTEXT_TEST\" \"$SHELLI_OVERRIDE\""
	if err := os.WriteFile(filepath.Join(dir, "show-context"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for index, cwd := range []string{"", "child"} {
		name := fmt.Sprintf("context-%d", index)
		cmd := run("create", name, "--cmd", "show-context", "--cwd", cwd, "--env", "SHELLI_OVERRIDE=override")
		cmd.Dir = dir
		cmd.Env = append(cmd.Env, "PATH="+dir)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create from caller context: %v\n%s", err, output)
		}
		socket := filepath.Join(dir, fmt.Sprintf("shelli-%d", os.Getuid()), "shelli.sock")
		waitForOutput(t, NewClientWithSocketPath(socket), name, filepath.Join(dir, cwd)+":caller:override")
	}
	parent, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(sessions[0].PID)).Output()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(parent)))
	if err != nil {
		t.Fatal(err)
	}
	sid, err := unix.Getsid(pid)
	if err != nil || sid != pid {
		t.Fatalf("auto-started daemon has session ID %d, pid %d: %v", sid, pid, err)
	}

	output, err = run("daemon", "--data-dir", filepath.Join(dir, "other")).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "already running") {
		t.Fatalf("manual start: %v\n%s", err, output)
	}
}

func TestRuntimeDirectory(t *testing.T) {
	dir := socketTestDir(t)
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		client := NewClientWithSocketPath(filepath.Join(link, "shelli.sock"))
		if _, err := client.List(); err == nil || !strings.Contains(err.Error(), "runtime directory") {
			t.Fatalf("unsafe directory error = %v", err)
		}
	})
	t.Run("mode", func(t *testing.T) {
		open := t.TempDir()
		if err := os.Chmod(open, 0755); err != nil {
			t.Fatal(err)
		}
		client := NewClientWithSocketPath(filepath.Join(open, "shelli.sock"))
		_, _ = client.List()
		info, err := os.Stat(open)
		if err != nil || info.Mode().Perm() != 0700 {
			t.Fatalf("runtime directory mode: %v, %v", info, err)
		}
	})
}

func TestStartPreservesLegacySocket(t *testing.T) {
	dir := socketTestDir(t)
	socket := filepath.Join(dir, "shelli.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			var req Request
			if json.NewDecoder(connection).Decode(&req) == nil {
				_ = json.NewEncoder(connection).Encode(Response{Success: req.Action == "ping", Data: "pong"})
			}
			connection.Close()
		}
	}()
	server, err := NewServer(WithSocketDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- server.Start() }()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "already running") {
			t.Fatalf("start: %v", err)
		}
	case <-time.After(time.Second):
		server.Shutdown()
		t.Fatal("start replaced the legacy daemon")
	}
	server.Shutdown()
	if !NewClientWithSocketPath(socket).Ping() {
		t.Fatal("failed start removed the legacy socket")
	}
}

func init() {
	ptyWriteTimeout = time.Second
}

func TestBlockedSendPreservesReads(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("blocked", CreateOptions{Command: "stty raw -echo; echo ready; exec sleep 10"}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "blocked", "ready")
	result := make(chan error, 1)
	go func() { result <- client.Send("blocked", strings.Repeat("x", 64*1024), false) }()
	if _, _, err := client.Read("blocked", ReadModeAll, 0, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "of 65536 bytes") {
			t.Fatalf("send error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PTY write did not time out")
	}
}

func TestBinarySend(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	if _, err := client.Create("binary", CreateOptions{Command: "stty raw -echo; echo ready; dd bs=1 count=3 2>/dev/null | od -An -tx1 | tr -s ' '"}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "binary", "ready")
	if err := client.Send("binary", "\xff\x80", true); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "binary", "ff 80 0a")
}

func TestBinarySendRejectsOldDaemon(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(socketTestDir(t), "legacy.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan Request, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		var request Request
		_ = json.NewDecoder(connection).Decode(&request)
		received <- request
		_ = json.NewEncoder(connection).Encode(Response{Success: true, Data: map[string]int{"start_position": 0}})
	}()
	client := NewClientWithSocketPath(listener.Addr().String())
	err = client.Send("legacy", "\xff", true)
	request := <-received
	if err == nil || request.Input != "" || request.Newline {
		t.Fatalf("old daemon got input %q with newline %t, client error %v", request.Input, request.Newline, err)
	}
}

func TestTextTerminalQuery(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	command := "stty raw -echo; printf ready; printf '\\033['; sleep 0.1; printf '0c'; dd bs=1 count=3 2>/dev/null | od -An -tx1 | tr -s ' '"
	if _, err := client.Create("query", CreateOptions{Command: command}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "query", "1b 5b 3f")
	position, err := client.size(context.Background(), "query", "", "")
	if err != nil || position.lastInput != 0 {
		t.Fatalf("query changed input position: %+v, %v", position, err)
	}
}

func TestKillThenCreate(t *testing.T) {
	storage := NewMemoryStorage(1024 * 1024)
	client, cleanup := setupTestServerWithStorage(t, storage)
	defer cleanup()
	for index := range 50 {
		if _, err := client.Create("replace", CreateOptions{Command: "sh"}); err != nil {
			t.Fatal(err)
		}
		if err := client.Kill("replace"); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Create("replace", CreateOptions{Command: "sh"}); err != nil {
			t.Fatal(err)
		}
		if err := client.Send("replace", "echo repla\"\"cement", true); err != nil {
			t.Fatal(err)
		}
		waitForOutput(t, client, "replace", "replacement")
		meta, err := storage.LoadMeta("replace")
		if err != nil || meta.State != StateRunning {
			t.Fatalf("replacement %d: %+v, %v", index, meta, err)
		}
		if err := client.Kill("replace"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionExitCode(t *testing.T) {
	storage, err := NewFileStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client, cleanup := setupTestServerWithStorage(t, storage)
	defer func() { cleanup() }()
	if _, err := client.Create("exit", CreateOptions{Command: "exit 7"}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		info, err := client.Info("exit")
		if err != nil {
			t.Fatal(err)
		}
		if info.State == string(StateStopped) {
			if info.ExitCode == nil || *info.ExitCode != 7 {
				t.Fatalf("exit info: %+v", info)
			}
			sessions, err := client.List()
			if err != nil || len(sessions) != 1 || sessions[0].ExitCode == nil || *sessions[0].ExitCode != 7 {
				t.Fatalf("list exit code: %+v, %v", sessions, err)
			}
			meta, err := storage.LoadMeta("exit")
			if err != nil || meta.ExitCode == nil || *meta.ExitCode != 7 {
				t.Fatalf("stored exit code: %+v, %v", meta, err)
			}
			cleanup()
			restarted, stopRestarted := setupTestServerWithStorage(t, storage)
			cleanup = stopRestarted
			info, err = restarted.Info("exit")
			if err != nil || info.ExitCode == nil || *info.ExitCode != 7 {
				t.Fatalf("recovered exit code: %+v, %v", info, err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("session did not exit")
}

func TestStopSignalsProcessGroup(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()

	marker := filepath.Join(t.TempDir(), "terminated")
	command := `trap 'exit 42' TERM; (trap '' HUP; trap 'echo terminated > "$GROUP_MARKER"; exit 0' TERM; echo ready; while :; do sleep 1; done) & wait`
	if _, err := client.Create("group", CreateOptions{Command: command, Env: []string{"GROUP_MARKER=" + marker}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "group", "ready")
	if err := client.Stop("group"); err != nil {
		t.Fatal(err)
	}
	info, err := client.Info("group")
	if err != nil || info.ExitCode == nil || *info.ExitCode != 42 {
		t.Fatalf("TERM exit code: %+v, %v", info, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "terminated\n" {
		t.Fatalf("TERM did not reach child in process group: %q, %v", data, err)
	}

	if _, err := client.Create("ignore", CreateOptions{Command: "trap '' TERM HUP; echo ready; exec sleep 15"}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "ignore", "ready")
	if err := client.Stop("ignore"); err != nil {
		t.Fatal(err)
	}
	info, err = client.Info("ignore")
	if err != nil || info.ExitCode == nil || *info.ExitCode != 128+int(syscall.SIGKILL) {
		t.Fatalf("KILL exit code: %+v, %v", info, err)
	}
}

func TestFileStorageDoesNotFollowSymlinks(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("target data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, store.outputPath("link")); err != nil {
		t.Fatal(err)
	}
	if err := store.Append("link", []byte("bad")); err == nil {
		t.Error("append followed output symlink")
	}
	if _, err := store.ReadAll("link"); err == nil {
		t.Error("read followed output symlink")
	}
}

func TestFileStorageCreateRollback(t *testing.T) {
	store, err := NewFileStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.metaPath("broken"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("broken", &SessionMeta{}); err == nil {
		t.Fatal("create should fail")
	}
	if _, err := os.Lstat(store.outputPath("broken")); !os.IsNotExist(err) {
		t.Fatalf("failed create left output: %v", err)
	}
}

func TestFileStorageRecoversCorruptMetadata(t *testing.T) {
	store, err := NewFileStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.metaPath("broken"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.outputPath("broken"), []byte("prior output"), 0600); err != nil {
		t.Fatal(err)
	}
	client, cleanup := setupTestServerWithStorage(t, store)
	defer cleanup()
	info, err := client.Info("broken")
	if err != nil || info.State != string(StateStopped) {
		t.Fatalf("recovered info: %+v, %v", info, err)
	}
	waitForOutput(t, client, "broken", "prior output")
	if err := client.Kill("broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Create("broken", CreateOptions{Command: "sh"}); err != nil {
		t.Fatal(err)
	}
}

type failingAppendStorage struct {
	OutputStorage
	result chan struct{}
}

func (storage failingAppendStorage) Append(_ string, _ []byte) error {
	select {
	case storage.result <- struct{}{}:
	default:
	}
	return fmt.Errorf("injected append failure")
}

func TestInfoShowsAppendFailure(t *testing.T) {
	store := failingAppendStorage{OutputStorage: NewMemoryStorage(1024), result: make(chan struct{}, 1)}
	client, cleanup := setupTestServerWithStorage(t, store)
	defer cleanup()
	if _, err := client.Create("failure", CreateOptions{Command: "echo output"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-store.result:
	case <-time.After(time.Second):
		t.Fatal("no append attempted")
	}
	info, err := client.Info("failure")
	if err != nil || info.OutputError != "injected append failure" {
		t.Fatalf("append failure info: %+v, %v", info, err)
	}
}

type failingCreateStorage struct {
	OutputStorage
	pid int
}

func (storage *failingCreateStorage) Create(_ string, meta *SessionMeta) error {
	storage.pid = meta.PID
	return fmt.Errorf("injected create failure")
}

func TestCreateFailureReapsChild(t *testing.T) {
	store := &failingCreateStorage{OutputStorage: NewMemoryStorage(1024)}
	server, err := NewServer(WithStorage(store))
	if err != nil {
		t.Fatal(err)
	}
	response := server.handleCreate(Request{Name: "failure", Command: "sleep 15"})
	if response.Success || !strings.Contains(response.Error, "injected create failure") {
		t.Fatalf("create should fail: %+v", response)
	}
	var status syscall.WaitStatus
	if store.pid <= 0 {
		t.Fatal("create did not start a child")
	}
	pid, err := syscall.Wait4(store.pid, &status, syscall.WNOHANG, nil)
	if err != syscall.ECHILD {
		if pid == 0 {
			_ = syscall.Kill(-store.pid, syscall.SIGKILL)
			_, _ = syscall.Wait4(store.pid, &status, 0, nil)
		}
		t.Fatalf("create did not reap child: pid %d, error %v", pid, err)
	}
}

func TestUnchangedReadPositionSkipsMetadataWrite(t *testing.T) {
	store, err := NewFileStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client, cleanup := setupTestServerWithStorage(t, store)
	defer cleanup()
	if _, err := client.Create("read", CreateOptions{Command: "echo ready; exec sleep 15"}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "read", "ready")
	if _, _, err := client.Read("read", ReadModeNew, 0, 0); err != nil {
		t.Fatal(err)
	}
	prior, err := os.Stat(store.metaPath("read"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.Read("read", ReadModeNew, 0, 0); err != nil {
		t.Fatal(err)
	}
	current, err := os.Stat(store.metaPath("read"))
	if err != nil || !os.SameFile(prior, current) {
		t.Fatalf("unchanged read rewrote metadata: %v", err)
	}
}

func TestTUIQueriesDuringLargeSend(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	command := `stty raw -echo; echo READY; sleep 0.2; awk 'BEGIN { for (i=0; i<20000; i++) printf "\033[6n" }'; printf '\r\nFINISHED\r\n'; exec cat >/dev/null`
	if _, err := client.Create("queries", CreateOptions{Command: command, TUIMode: true}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "queries", "READY")
	sent := make(chan error, 1)
	go func() { sent <- client.Send("queries", strings.Repeat("x", 64*1024), false) }()
	select {
	case err := <-sent:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(900 * time.Millisecond):
		t.Fatal("terminal replies stalled the send")
	}
	waitForOutput(t, client, "queries", "FINISHED")
}

func TestLeaderExitDrainsDescendantOutput(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux keeps the PTY open for descendants after the leader exits; macOS revokes it")
	}
	client, cleanup := setupTestServer(t)
	defer cleanup()
	command := "trap '' HUP; (sleep 0.6; echo FINAL) & exit 7"
	if _, err := client.Create("descendant", CreateOptions{Command: command}); err != nil {
		t.Fatal(err)
	}
	output, _, err := client.WaitRead(context.Background(), "descendant", "", WaitOptions{WaitPattern: "FINAL", TimeoutSec: 2})
	if err != nil || !strings.Contains(output, "FINAL") {
		t.Fatalf("descendant output = %q, error = %v", output, err)
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		info, err := client.Info("descendant")
		if err != nil {
			t.Fatal(err)
		}
		if info.State == string(StateStopped) {
			if info.ExitCode == nil || *info.ExitCode != 7 {
				t.Fatalf("exit info: %+v", info)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("session did not stop after the descendant closed the PTY")
}

func TestLeaderExitPreservesFinalBurst(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	// Disable terminal newline translation so the comparison checks the child's exact bytes.
	command := `stty -opost || exit; awk 'BEGIN { for (i=0; i<20000; i++) print "FINAL" }'; exit 7`
	if _, err := client.Create("burst", CreateOptions{Command: command}); err != nil {
		t.Fatal(err)
	}
	output, _, err := client.WaitRead(context.Background(), "burst", "", WaitOptions{SettleMs: 2000, TimeoutSec: 2})
	if err != nil || output != strings.Repeat("FINAL\n", 20000) {
		t.Fatalf("final burst: got %d bytes in %d of 20000 lines, error = %v", len(output), strings.Count(output, "\n"), err)
	}
	info, err := client.Info("burst")
	if err != nil || info.ExitCode == nil || *info.ExitCode != 7 {
		t.Fatalf("exit info: %+v, %v", info, err)
	}
}

func TestPTYCloseDoesNotSignalRunningLeader(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	command := "exec 0<&- 1>&- 2>&-; sleep 0.3; exit 7"
	if _, err := client.Create("closed", CreateOptions{Command: command}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.WaitRead(context.Background(), "closed", "", WaitOptions{SettleMs: 2000, TimeoutSec: 2}); err != nil {
		t.Fatal(err)
	}
	info, err := client.Info("closed")
	if err != nil || info.ExitCode == nil || *info.ExitCode != 7 {
		t.Fatalf("exit info: %+v, %v", info, err)
	}
}

func TestKillSignalsGroupAfterLeaderExit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("macOS ends the session when the leader exits and revokes the PTY")
	}
	client, cleanup := setupTestServer(t)
	defer cleanup()
	marker := filepath.Join(t.TempDir(), "terminated")
	command := `trap '' HUP; (trap 'echo terminated > "$GROUP_MARKER"; exit 0' TERM; echo READY; sleep 4) & exit 7`
	if _, err := client.Create("orphan", CreateOptions{Command: command, Env: []string{"GROUP_MARKER=" + marker}}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "orphan", "READY")
	time.Sleep(300 * time.Millisecond)
	if err := client.Kill("orphan"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "terminated\n" {
		t.Fatalf("TERM did not reach the descendant: %q, %v", data, err)
	}
}

func TestStopFinishesWhileAnotherGroupHoldsPTY(t *testing.T) {
	client, cleanup := setupTestServer(t)
	defer cleanup()
	command := `exec bash -c 'set -m; (trap "" HUP TERM; echo READY; exec sleep 3) & wait'`
	if _, err := client.Create("other-group", CreateOptions{Command: command}); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, client, "other-group", "READY")
	started := time.Now()
	if err := client.Stop("other-group"); err != nil || time.Since(started) > time.Second {
		t.Fatalf("stop returned after %v: %v", time.Since(started), err)
	}
}
