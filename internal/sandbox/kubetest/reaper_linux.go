package kubetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// reap runs the pod's runtime below this process, says its pid on stdout, and
// reaps whatever the pod orphans until the runtime is over, which is the pod's
// end: then it kills what is left and returns.
func reap() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_CHILD_SUBREAPER: %w", err)
	}
	if err := os.Setenv(reaperEnv, asRuntime); err != nil {
		return err
	}
	served, err := os.StartProcess(os.Args[0], os.Args[:1], &os.ProcAttr{
		Env:   os.Environ(),
		Files: []*os.File{nil, nil, os.Stderr, os.NewFile(3, "spawns")}})
	if err != nil {
		return fmt.Errorf("start the pod's runtime: %w", err)
	}
	fmt.Println(served.Pid)
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			return fmt.Errorf("wait for the pod's processes: %w", err)
		case pid == served.Pid:
			killAll()
			if ws.ExitStatus() != 0 {
				return fmt.Errorf("the pod's runtime ended %v", ws)
			}
			return nil
		}
	}
}

// serveExecs is the pod's runtime: it serves spawns until the suite closes the
// socket, which is the pod's end.
func serveExecs() error {
	conn, err := net.FileConn(os.NewFile(3, "reaper"))
	if err != nil {
		return err
	}
	sock, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("fd 3 is no unix socket")
	}
	r := &execs{status: map[int]*os.File{}, spawned: make(chan struct{}, 1)}
	go r.wait()
	buf, oob := make([]byte, 1<<18), make([]byte, unix.CmsgSpace(4*4))
	for {
		n, oobn, _, _, err := sock.ReadMsgUnix(buf, oob)
		if errors.Is(err, io.EOF) {
			break // THE SUITE CLOSED THE SOCKET: the pod ended. Go reads a seqpacket's zero read as EOF.
		}
		if err != nil {
			return fmt.Errorf("read a spawn: %w", err)
		}
		files, err := received(oob[:oobn])
		if err != nil {
			return err
		}
		var req spawn
		err = json.Unmarshal(buf[:n], &req)
		if err == nil && (len(files) != 4 || len(req.Argv) == 0) {
			err = fmt.Errorf("%d files and %d words of argv, want 4 and some", len(files), len(req.Argv))
		}
		if err != nil {
			for _, f := range files {
				_ = f.Close()
			}
			return fmt.Errorf("a spawn that is not one: %w", err)
		}
		r.start(req, files)
	}
	return nil
}

// received is the files a message's control data carries.
func received(oob []byte) ([]*os.File, error) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, err
	}
	var files []*os.File
	for _, m := range msgs {
		fds, err := unix.ParseUnixRights(&m)
		if err != nil {
			return nil, err
		}
		for _, fd := range fds {
			files = append(files, os.NewFile(uintptr(fd), "spawned"))
		}
	}
	return files, nil
}

// execs is the state of one pod's runtime: where each exec shell's status
// goes, by its pid.
type execs struct {
	mu      sync.Mutex
	status  map[int]*os.File
	spawned chan struct{}
}

// start starts req's shell in a session of its own on its three files, its
// status to go to the fourth. Held under the lock, so the wait that reaps the
// shell finds where its status goes.
func (r *execs) start(req spawn, files []*os.File) {
	r.mu.Lock()
	defer r.mu.Unlock()
	proc, err := os.StartProcess(req.Argv[0], req.Argv, &os.ProcAttr{Dir: req.Dir, Env: req.Env,
		Files: files[:3], Sys: &syscall.SysProcAttr{Setsid: true}})
	for _, f := range files[:3] {
		_ = f.Close()
	}
	if err != nil {
		_, _ = fmt.Fprintf(files[3], "start %v\n", err)
		_ = files[3].Close()
		return
	}
	r.status[proc.Pid] = files[3]
	select {
	case r.spawned <- struct{}{}:
	default:
	}
}

// wait reaps every exec's shell, what it orphaned being the reaper's, and
// writes each shell's status as a shell reports it: its exit, or 128 and
// the signal that ended it.
func (r *execs) wait() {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.ECHILD):
			<-r.spawned
			continue
		case err != nil:
			return
		}
		code := ws.ExitStatus()
		if ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
		r.mu.Lock()
		f, ok := r.status[pid]
		delete(r.status, pid)
		r.mu.Unlock()
		if ok {
			_, _ = f.WriteString(strconv.Itoa(code) + "\n")
			_ = f.Close()
		}
	}
}

// killAll kills every process below this one until none is left, and reaps
// each.
func killAll() {
	self := os.Getpid()
	for {
		for _, pid := range descendants(self) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		// Blocks for one to end, so a listing is read again only once it can
		// have changed; ECHILD is nothing left.
		if _, err := syscall.Wait4(-1, nil, 0, nil); err != nil && !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}

// descendants are the pids whose parents lead to root, read off /proc.
func descendants(root int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(raw)
		fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(fields) < 2 {
			continue
		}
		if ppid, err := strconv.Atoi(fields[1]); err == nil {
			children[ppid] = append(children[ppid], pid)
		}
	}
	var out []int
	queue := []int{root}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		for _, child := range children[pid] {
			out = append(out, child)
			queue = append(queue, child)
		}
	}
	return out
}

// socketPair is the suite's end and the reaper's of one pod's spawn socket,
// a packet socket so each spawn is one message.
func socketPair() (ours, theirs *os.File, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(fds[0]), "suite"), os.NewFile(uintptr(fds[1]), "reaper"), nil
}

// sendSpawn sends req to the reaper, fds riding beside it.
func sendSpawn(sock *net.UnixConn, req []byte, fds []int) error {
	_, _, err := sock.WriteMsgUnix(req, unix.UnixRights(fds...), nil)
	return err
}
