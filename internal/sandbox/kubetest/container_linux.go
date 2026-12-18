package kubetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/shellword"
)

// socketEnv names the socket an exec asks its container on ([askExec]).
const socketEnv = "CREWLET_KUBETEST_SOCKET"

// Container stands in for one running container: its processes run on this
// machine under a pid 1 and a runtime of their own, as a pod's do.
type Container struct {
	pod    *reaperConn
	socket string
}

// NewContainer is a running container with nothing in it, gone with t and
// everything in it.
func NewContainer(t testing.TB) *Container {
	t.Helper()
	pod, err := startReaper()
	if err != nil {
		t.Fatalf("starting a container: %v", err)
	}
	t.Cleanup(func() {
		_ = pod.sock.Close()
		if ended := pod.cmd.Wait(); ended != nil {
			t.Errorf("the container's processes may have outlived it: %v", ended)
		}
	})
	dir, err := os.MkdirTemp("", "crewlet-kubetest-") //nolint:usetesting // t.TempDir() is past a socket path's 107 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	c := &Container{pod: pod, socket: filepath.Join(dir, "exec")}
	listener, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: c.socket, Net: "unixpacket"})
	if err != nil {
		t.Fatalf("listening for execs: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return // closed with the container
			}
			if err := c.forward(conn); err != nil {
				t.Errorf("an exec in the container: %v", err)
			}
			_ = conn.Close()
		}
	}()
	return c
}

// Exec is the shell text that runs "$@" in the container in the place of a
// container runtime's `exec`: on this shell's streams, ending as it ends.
func (c *Container) Exec() string {
	return reaperEnv + "=" + asExec + " " + socketEnv + "=" + shellword.Quote(c.socket) + " exec " +
		shellword.Quote(os.Args[0]) + ` "$@"`
}

// forward hands one exec asked for on conn to the container's runtime.
func (c *Container) forward(conn *net.UnixConn) error {
	buf, oob := make([]byte, 1<<18), make([]byte, unix.CmsgSpace(4*4))
	n, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
	if err != nil {
		return err
	}
	files, err := received(oob[:oobn])
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	if err != nil {
		return err
	}
	var req spawn
	if err = json.Unmarshal(buf[:n], &req); err != nil {
		return err
	}
	for i := range req.Argv {
		if req.Argv[i], err = c.pod.ends.inScript(req.Argv[i]); err != nil {
			return err
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	fds := make([]int, len(files))
	for i, f := range files {
		fds[i] = int(f.Fd())
	}
	return sendSpawn(c.pod.sock, body, fds)
}

// askExec is a container runtime's `exec`: it asks the container to run this
// process's arguments on its streams, and exits as they do.
func askExec() error {
	conn, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: os.Getenv(socketEnv), Net: "unixpacket"})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	says, status, err := os.Pipe()
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	req, err := json.Marshal(spawn{Argv: os.Args[1:], Dir: dir, Env: slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, reaperEnv+"=") || strings.HasPrefix(kv, socketEnv+"=")
	})})
	if err != nil {
		return err
	}
	if err = sendSpawn(conn, req, []int{0, 1, 2, int(status.Fd())}); err != nil {
		return err
	}
	_ = status.Close()
	raw, err := io.ReadAll(says)
	if err != nil {
		return err
	}
	var code int
	if _, err := fmt.Sscan(string(raw), &code); err != nil {
		return errors.New("the container ended the exec: " + string(raw))
	}
	os.Exit(code)
	return nil
}
