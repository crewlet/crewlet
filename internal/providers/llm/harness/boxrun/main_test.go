package boxrun

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// standIn marks a re-execution of this test binary as a child that a case runs,
// in place of its cases, and says which ([standInRoles]). callAt is the socket a
// child calls.
const (
	standIn = "CREWLET_BOXRUN_STAND_IN"
	callAt  = "CREWLET_BOXRUN_CALL"
)

// standInRoles are what a child does in place of a harness, and what a helper does.
var standInRoles = map[string]func(){
	// box is a box's end of its run.
	"box": func() {
		err := error(nil)
		if !slices.Equal(os.Args[1:], []string{"-adapter", Adapter}) {
			err = fmt.Errorf("it was started with %q", os.Args[1:])
		} else {
			err = do(context.Background(), os.Stdin, os.Stdout, finds(""))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(8)
		}
	},
	// echo copies its stdin to its stdout.
	"echo": func() { _, _ = io.Copy(os.Stdout, os.Stdin) },
	// fail says where it runs on stdout and a line on stderr, and exits 3.
	"fail": func() {
		dir, _ := os.Getwd()
		fmt.Println(dir)
		fmt.Fprintln(os.Stderr, "it went wrong")
		os.Exit(3)
	},
	// die is ended by a signal.
	"die": func() {
		fmt.Println("about to die")
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	},
	// flood prints without an end, and without a line.
	"flood": func() {
		for chunk := make([]byte, 1<<20); ; {
			if _, err := os.Stdout.Write(chunk); err != nil {
				os.Exit(4)
			}
		}
	},
	// env prints two of its variables.
	"env": func() { fmt.Println(os.Getenv("OF_THE_BOX"), os.Getenv("OF_BOTH")) },
	// stay says that it is up, and stays until it is killed: a SIGTERM only
	// makes it say so, on its stdout and in a file.
	"stay": func() {
		terminated := make(chan os.Signal, 1)
		signal.Notify(terminated, syscall.SIGTERM)
		fmt.Println("up " + strconv.Itoa(os.Getpid()))
		for range terminated {
			fmt.Println("asked to stop")
			_ = os.WriteFile("last", []byte("asked to stop"), 0o600)
		}
	},
	// call says hello to the socket it was told of, that it is done talking,
	// and then prints what it hears.
	"call": func() {
		conn := standInCall()
		_, _ = io.WriteString(conn, "hello")
		_ = conn.CloseWrite()
		_, _ = io.Copy(os.Stdout, conn)
	},
	// steps prints a line, and another once the socket has said something.
	"steps": func() {
		fmt.Println("one")
		if _, err := io.ReadFull(standInCall(), make([]byte, 1)); err != nil {
			fmt.Println("nobody heard:", err)
			os.Exit(5)
		}
		fmt.Println("two")
	},
	// renews writes its login anew and adds a line to its record, waits until the
	// socket has said something, and does both again, twice.
	"renews": func() {
		conn := standInCall()
		for i := range 3 {
			record, err := os.OpenFile("run-1.record", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				_, err = fmt.Fprintf(record, "request %d\n", i)
				err = errors.Join(err, record.Close(), os.WriteFile("login", fmt.Appendf(nil, "login %d", i), 0o600))
			}
			if err != nil {
				fmt.Println(err)
				os.Exit(6)
			}
			if i == 2 {
				return // the last of both is left to the end
			}
			if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
				fmt.Println("nobody heard:", err)
				os.Exit(5)
			}
		}
	},
	// asks has the socket put a file for it, waits to hear that it is there, and prints
	// it, twice.
	"asks": func() {
		conn := standInCall()
		for range 2 {
			if _, err := conn.Write([]byte{1}); err != nil {
				fmt.Println(err)
				os.Exit(6)
			}
			if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
				fmt.Println("nobody answered:", err)
				os.Exit(5)
			}
			answer, err := os.ReadFile("answers/one.json")
			if err != nil {
				fmt.Println(err)
				os.Exit(6)
			}
			_, _ = os.Stdout.Write(answer)
		}
	},
	// notes adds a line to the notes of its directory and prints them all, and
	// leaves beside them what is awkward to carry.
	"notes": func() {
		notes, err := os.OpenFile("notes", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = fmt.Fprintln(notes, "one more")
		}
		all, rerr := os.ReadFile("notes")
		if err != nil || rerr != nil {
			fmt.Println(err, rerr)
			os.Exit(6)
		}
		fmt.Print(string(all))
		if string(all) != "one more\n" {
			return // what the first run left is all there is
		}
		_ = os.Mkdir("shut", 0o700)
		_ = os.WriteFile("shut/unreadable", []byte("still here"), 0o200)
		_ = os.Chmod("shut", 0o300)
		_ = syscall.Mkfifo("pipe", 0o600)
		_ = os.Symlink("/nowhere/at/all", "dangling")
	},
}

func standInCall() *net.UnixConn {
	conn, err := net.Dial("unix", os.Getenv(callAt))
	if err != nil {
		fmt.Println("nothing listens:", err)
		os.Exit(7)
	}
	// A case that never answers must fail, not hang.
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	return conn.(*net.UnixConn)
}

// TestMain plays the child this binary was re-executed as, else runs the suite:
// a stand-in dispatched from a test function would be reported as one.
func TestMain(m *testing.M) {
	if role := os.Getenv(standIn); role != "" {
		standInRoles[role]()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// childOf is a child that plays role in dir, told env beside what a stand-in is.
func childOf(t *testing.T, role string, env ...string) childrun.Spec {
	t.Helper()
	return childrun.Spec{
		Binary: os.Args[0], Dir: t.TempDir(), OutDir: t.TempDir(), Grace: 5 * time.Second,
		Env: append(env, standIn+"="+role, procgrouptest.GORACE+"="+procgrouptest.StandInRaceOptions()),
	}
}

// aBox is a box that is this process, whose looks at its network find open, one after another.
func aBox(open ...string) Exec {
	return boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
		return do(ctx, stdin, stdout, finds(open...))
	})
}

// finds is a watch that finds each of open in its turn, and looks no more.
func finds(open ...string) watch {
	return func(_ context.Context, _ []netip.AddrPort, say func(string) error) {
		for _, one := range open {
			_ = say(one)
		}
	}
}

// openAndRun gives job to a box that is opened for it.
func openAndRun(ctx context.Context, start Exec, helper Helper, job Job) (*Outcome, error) {
	b, err := Open(ctx, start, helper, nil)
	if err != nil {
		return nil, err
	}
	return b.Run(ctx, job)
}

// begin has b, played by a case, say that its network is closed and ask for its run.
func begin(ctx context.Context, b *boxEnd) error {
	if err := b.send(ctx, pathNetwork, nil); err != nil {
		return err
	}
	return b.read(ctx, pathJob, &jobMessage{})
}

// aMachine is what a box that is this process says it is, and aHelper what it is
// given for that, which nothing runs.
const aMachine = "Linux x86_64"

func aHelper(string) ([]byte, error) { return []byte("a helper\nof two lines"), nil }

// boxOf is a box that is this process, end in the place of its helper.
func boxOf(end func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) error) Exec {
	return func(ctx context.Context, _ []string, stdin io.Reader, stdout, stderr io.Writer) error {
		from := bufio.NewReader(stdin)
		_, _ = fmt.Fprintln(stdout, aMachine)
		size, err := from.ReadString('\n')
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(strings.TrimSpace(size))
		if err != nil {
			return err
		}
		if _, err := from.Discard(n); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stdout, handed)
		return end(ctx, from, stdout, stderr)
	}
}

// said collects the lines of one stream.
type said struct{ lines []string }

func (s *said) line(l string) { s.lines = append(s.lines, l) }

func (s *said) String() string { return strings.Join(s.lines, "\n") }
