package mailserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/walled"
)

func init() {
	left = processes
	standIn = func(command string) {
		job := plays
		if command == plainCommand {
			encryption.once.Do(func() {}) // so that there is none
			job = work
		}
		if err := walled.Run(command, os.Args[2:], job); err != nil {
			fmt.Fprintln(os.Stderr, err)
			syscall.Exit(1)
		}
		syscall.Exit(0)
	}
}

// early is the name of a server whose email has the process of its proof fall before it is there.
const early = "early.example.com"

// plays is a process behind the same walls that does what a script says, a step on each line,
// where the package's own would do its job. The script is the email, or where there is none to
// open the name to say hello with, or the one that a talk answers by.
func plays(ctx context.Context, ch *walled.Channel, conn *net.TCPConn) {
	var do order
	if ch.Receive(ctx, &do) != nil {
		return
	}
	if do.Envelope.Helo == early {
		panic(theirs)
	}
	script := do.Visit.Name + do.Caller.Name
	if do.Job != JobDeliver && do.Job != JobTalk {
		email, err := whole(ctx, ch, do.Size)
		if err != nil {
			return
		}
		script = string(email)
	}
	for step := range strings.Lines(script) {
		what, with, _ := strings.Cut(strings.TrimSuffix(step, "\n"), " ")
		if err := steps[what](ctx, ch, conn, with); err != nil {
			return
		}
	}
}

// kept is what a process holds until it ends.
var kept []byte

var steps = map[string]func(ctx context.Context, ch *walled.Channel, conn *net.TCPConn, with string) error{
	// say sends a message as it stands.
	"say": func(ctx context.Context, ch *walled.Channel, _ *net.TCPConn, with string) error {
		return ch.Send(ctx, json.RawMessage(with))
	},
	"hear": func(ctx context.Context, ch *walled.Channel, _ *net.TCPConn, _ string) error {
		return ch.Receive(ctx, new(json.RawMessage))
	},
	"take": func(ctx context.Context, ch *walled.Channel, _ *net.TCPConn, _ string) error {
		_, err := ch.ReceiveStream(ctx, io.Discard, 1<<30)
		return err
	},
	"stream": func(ctx context.Context, ch *walled.Channel, _ *net.TCPConn, with string) error {
		_, err := ch.SendStream(ctx, strings.NewReader(with))
		return err
	},
	// flood sends a stream of as many bytes.
	"flood": func(ctx context.Context, ch *walled.Channel, _ *net.TCPConn, with string) error {
		size, err := strconv.ParseInt(with, 10, 64)
		if err == nil {
			_, err = ch.SendStream(ctx, io.LimitReader(nothing{}, size))
		}
		return err
	},
	"wait": func(ctx context.Context, _ *walled.Channel, _ *net.TCPConn, _ string) error {
		<-ctx.Done()
		return ctx.Err()
	},
	"stay":  func(context.Context, *walled.Channel, *net.TCPConn, string) error { select {} },
	"leave": func(context.Context, *walled.Channel, *net.TCPConn, string) error { return io.EOF },
	"exit":  func(context.Context, *walled.Channel, *net.TCPConn, string) error { syscall.Exit(0); return nil },
	"panic": func(_ context.Context, _ *walled.Channel, _ *net.TCPConn, with string) error { panic(with) },
	"note": func(_ context.Context, _ *walled.Channel, _ *net.TCPConn, with string) error {
		fmt.Fprintln(os.Stderr, with)
		return nil
	},
	// hold takes as many mebibytes and keeps them.
	"hold": func(_ context.Context, _ *walled.Channel, _ *net.TCPConn, with string) error {
		most, err := strconv.Atoi(with)
		if err != nil {
			return err
		}
		kept = make([]byte, most<<20)
		for i := 0; i < len(kept); i += 4096 {
			kept[i] = 1
		}
		return nil
	},
	"compute": func(context.Context, *walled.Channel, *net.TCPConn, string) error {
		for range runtime.GOMAXPROCS(0) {
			go func() {
				for n := 0; ; n++ {
					_ = n
				}
			}()
		}
		select {}
	},
	// tell answers on the connection that was handed over.
	"tell": func(_ context.Context, _ *walled.Channel, conn *net.TCPConn, with string) error {
		_, err := io.WriteString(conn, with+"\r\n")
		return err
	},
	// look says what this process has, as the name of who wrote the email.
	"look": func(ctx context.Context, ch *walled.Channel, _ *net.TCPConn, _ string) error {
		has := []string{"env " + strings.Join(os.Environ(), " "), "args " + strings.Join(os.Args[:2], " ")}
		for _, path := range []string{"/", "/etc/hosts", "/proc/self/environ", "/etc/resolv.conf"} {
			if _, err := os.Open(path); err == nil {
				has = append(has, "opens "+path)
			}
		}
		for fd := range 64 {
			if kind, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); err == nil {
				has = append(has, "fd "+strconv.Itoa(fd)+" "+strconv.Itoa(kind&unix.O_ACCMODE))
			}
		}
		text, err := json.Marshal(map[string]any{"result": map[string]any{"writer": "ada@example.com", "name": strings.Join(has, ","),
			"proven": "no", "reason": "unproven", "both": "no", "spf": map[string]any{"verdict": "none", "aligned": "no"}}})
		if err != nil {
			return err
		}
		return ch.Send(ctx, json.RawMessage(text))
	},
}

// played is a server whose processes play a script.
func played(t testing.TB, o Options) *Server {
	t.Helper()
	s := opened(t, o)
	s.command = standInCommand
	return s
}

// children are the processes that this one started and has not heard the end of.
func children() (pids []int) {
	of, err := filepath.Glob("/proc/self/task/*/children")
	if err != nil {
		panic(err)
	}
	for _, path := range of {
		all, _ := os.ReadFile(path) // its thread may be gone
		for _, child := range strings.Fields(string(all)) {
			pid, err := strconv.Atoi(child)
			if err != nil {
				panic(err)
			}
			pids = append(pids, pid)
		}
	}
	return pids
}

// processes are the ones of this package among them that still are.
func processes() []int {
	return slices.DeleteFunc(children(), func(pid int) bool {
		is, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		args := strings.Split(string(is), "\x00")
		return len(args) < 2 || !slices.Contains([]string{WorkerCommand, standInCommand, plainCommand}, args[1])
	})
}

// ended waits until each of the children has ended, by the kernel's own word. One that is about
// to has no name any more, and may still have its descriptors.
func ended(t *testing.T) {
	t.Helper()
	for _, pid := range children() {
		fd, err := unix.PidfdOpen(pid, 0)
		if errors.Is(err, unix.ESRCH) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for err = unix.EINTR; errors.Is(err, unix.EINTR); {
			_, err = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, -1)
		}
		if _ = unix.Close(fd); err != nil {
			t.Fatal(err)
		}
	}
}

// connected is a TCP connection's two ends.
func connected(t testing.TB) (its, mine *net.TCPConn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	out, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	in, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = in.Close(), out.Close() })
	return in.(*net.TCPConn), out.(*net.TCPConn)
}

// far is another mail server at the end of a connection. It answers each command by its word,
// and keeps what it heard.
type far struct {
	conn    net.Conn
	in      *bufio.Reader
	answers map[string]string // by the word of a command, `` for the greeting and `.` for the end
	secure  func(net.Conn) net.Conn

	mu    sync.Mutex
	heard bytes.Buffer
	whole chan struct{} // closed once it has heard the end of an email
	done  chan struct{} // closed once the connection is over
}

// leaves is an answer, or the end of one, behind which a mail server breaks off.
const leaves = "\x00"

// serves has a mail server at the other end of a connection, until that is over. Where it has
// no answer of its own it says yes, and to one that is empty nothing.
func serves(conn net.Conn, answers map[string]string, secure func(net.Conn) net.Conn) *far {
	f := &far{conn: conn, in: bufio.NewReader(conn), answers: answers, secure: secure, whole: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(f.done)
		defer func() { _ = f.conn.Close() }()
		if !f.answer("", "220 hello") {
			return
		}
		for {
			line, err := f.line()
			if err != nil {
				return
			}
			word, _, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
			switch word {
			case "STARTTLS":
				f.answer(word, "220 go on")
				f.conn = f.secure(f.conn)
				f.in = bufio.NewReader(f.conn)
				continue
			case "DATA":
				if !f.answer(word, "354 go on") {
					return
				}
				if f.answers[word] != "" && !strings.HasPrefix(f.answers[word], "354") {
					continue
				}
				for line != ".\r\n" {
					if line, err = f.line(); err != nil {
						return
					}
				}
				word = "."
				close(f.whole)
			case "QUIT":
				return
			}
			if !f.answer(word, "250 yes") {
				return
			}
		}
	}()
	return f
}

func (f *far) line() (string, error) {
	line, err := f.in.ReadString('\n')
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heard.WriteString(line)
	return line, err
}

// answer says what there is to say to a word, and whether the talk goes on.
func (f *far) answer(word, usual string) bool {
	said, own := f.answers[word]
	if !own {
		said = usual
	}
	said, over := strings.CutSuffix(said, leaves)
	if said != "" {
		_, _ = io.WriteString(f.conn, said+"\r\n")
	}
	return !over
}

// hears is all that it heard, once the connection is over.
func (f *far) hears() string {
	<-f.done
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heard.String()
}

var errNoMore = errors.New("somebody else has it by now")
