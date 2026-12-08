package kubetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// A pod's processes run under a REAPER of their own: the suite's test binary
// run again as a child subreaper (PR_SET_CHILD_SUBREAPER), standing in for a
// pod's pause process, which shares the pod's process namespace and reaps
// what a box's exec leaves behind. Without it a job orphaned by its exec
// shell would be reaped by whatever runs as the suite's PID 1, which in a
// container is often nothing, and `kill -0` reads a zombie as alive. Each
// exec's shell is started in a session of its own, as runc starts one. When
// the pod ends its reaper kills every process left, as the runtime does when
// a container exits.

// reaperEnv marks the test binary run as a reaper; its socket is fd 3.
const reaperEnv = "CREWLET_KUBETEST_REAPER"

// RunReaper runs this process as a pod's reaper, and exits, where the suite
// started it as one; it returns at once otherwise. A suite using a [Cluster]
// calls it first in its TestMain.
func RunReaper() {
	if os.Getenv(reaperEnv) == "" {
		return
	}
	if err := reap(); err != nil {
		fmt.Fprintln(os.Stderr, "kubetest reaper:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// spawn is one exec's request: its argv, environment and working directory,
// its four files (stdin, stdout, stderr, and where its exit status goes)
// riding beside it as SCM_RIGHTS.
type spawn struct {
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
}

// reap serves spawns until the suite closes the socket, then kills what is
// left and returns.
func reap() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_CHILD_SUBREAPER: %w", err)
	}
	conn, err := net.FileConn(os.NewFile(3, "reaper"))
	if err != nil {
		return err
	}
	sock, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("fd 3 is no unix socket")
	}
	r := &reaper{status: map[int]*os.File{}, spawned: make(chan struct{}, 1)}
	go r.wait()
	buf, oob := make([]byte, 1<<16), make([]byte, unix.CmsgSpace(4*4))
	for {
		n, oobn, _, _, err := sock.ReadMsgUnix(buf, oob)
		if err != nil || n == 0 {
			break
		}
		files, err := received(oob[:oobn])
		if err != nil {
			return err
		}
		var req spawn
		if err := json.Unmarshal(buf[:n], &req); err != nil || len(files) != 4 || len(req.Argv) == 0 {
			for _, f := range files {
				_ = f.Close()
			}
			return fmt.Errorf("a spawn that is not one: %v", err)
		}
		r.start(req, files)
	}
	r.killAll()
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

// reaper is the state of one pod's reaper: where each exec shell's status
// goes, by its pid.
type reaper struct {
	mu      sync.Mutex
	status  map[int]*os.File
	spawned chan struct{}
}

// start starts req's shell in a session of its own on its three files, its
// status to go to the fourth. Held under the lock, so the wait that reaps the
// shell finds where its status goes.
func (r *reaper) start(req spawn, files []*os.File) {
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

// wait reaps every child, an exec shell or a job its exit orphaned, and
// writes each shell's status as a shell reports it: its exit, or 128 and
// the signal that ended it.
func (r *reaper) wait() {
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

// killAll kills every process below this one until none is left, the wait
// reaping each.
func (r *reaper) killAll() {
	self := os.Getpid()
	for {
		left := descendants(self)
		if len(left) == 0 {
			return
		}
		for _, pid := range left {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		runtime.Gosched()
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
