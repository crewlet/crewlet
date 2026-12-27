package walled

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// THESE WAYS OUT ARE TRIED AT EACH START. An engine and its processes go by one list, so neither
// would miss a try that is gone from it, and this case is a second one.
func TestWhatIsTried(t *testing.T) {
	want := []string{"read a file past Landlock", "read a file", "read its engine's environment", "list a folder", "write a file",
		"cut a file short", "rename a file", "change a file's rights", "ask whether a file is there", "start a program",
		"start its own binary", "open a TCP connection", "send a datagram", "open a Unix socket", "signal its engine",
		"make calls through io_uring"}
	if runtime.GOARCH == "amd64" {
		want = append(want, "open a socket by the call's other number")
	}
	is := []string{landlockTry.name}
	for _, t := range tries {
		is = append(is, t.name)
	}
	if !slices.Equal(is, want) {
		t.Errorf("a process tries to %q, want %q", is, want)
	}
}

// unwalled makes every try of a process behind its walls with none around it, and says
// what became of them.
func unwalled() {
	var at targets
	if err := json.Unmarshal([]byte(os.Args[2]), &at); err != nil {
		panic(err)
	}
	came, err := tryAll(at, true, func() error { return nil })
	if err != nil {
		panic(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(came); err != nil {
		panic(err)
	}
}

func init() { standIns["unwalled"] = unwalled }

// EVERY TRY IS ONE THAT WORKS where nothing stands in its way. One that fails there says
// nothing of the walls where it fails behind them.
func TestEveryTryWorksWithoutTheWalls(t *testing.T) {
	at, clear, err := lay(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	given, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "unwalled", string(given))
	cmd.Stderr = os.Stderr
	said, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var came []map[string]string
	if err := json.Unmarshal(said, &came); err != nil {
		t.Fatal(err)
	}
	if len(came) != atOnce {
		t.Fatalf("%d threads tried, want %d", len(came), atOnce)
	}
	for _, try := range append(slices.Clip(tries), landlockTry) {
		why := missing(try.name)
		if why != "" {
			t.Logf("this machine lets nobody %s: %s", try.name, why)
		}
		for _, of := range came {
			if is := of[try.name]; is != done && why == "" {
				t.Errorf("without walls it could not %s: %q", try.name, is)
			}
		}
	}

	clear()
	if _, err := os.Stat(at.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder it tried on is still there (%v)", err)
	}
	for network, address := range map[string]string{"tcp": at.TCP, "unix": at.Unix} {
		if c, err := net.Dial(network, address); err == nil {
			_ = c.Close()
			t.Errorf("somebody still listens on %s", address)
		}
	}
}

// missing is why nobody on this machine can make a try, or nothing: x32's calls are left
// out of many kernels, io_uring is switched off by some and by a container's own filter,
// and a container's temporary files are often on a file system that starts none.
func missing(name string) string {
	switch name {
	case numberTry:
		// Asked as [tryAll] does: a filter around this machine can end whoever asks.
		asks, there := trying{came: make(chan string, 1)}, make(chan struct{})
		go apart(func() {
			asks.id = unix.Gettid()
			close(there)
			_, _, errno := unix.Syscall(otherNumbers|unix.SYS_GETPID, 0, 0, 0)
			asks.came <- errno.Error()
		})
		<-there
		if is, said := asks.next(); !said {
			return "a filter ends the thread that tries"
		} else if is != unix.Errno(0).Error() {
			return is
		}
	case ringTry:
		if _, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 0, 0, 0); errno == unix.EPERM || errno == unix.ENOSYS {
			return errno.Error()
		}
	case "start a program":
		var fs unix.Statfs_t
		if unix.Statfs(os.TempDir(), &fs) == nil && fs.Flags&unix.ST_NOEXEC != 0 {
			return os.TempDir() + " is mounted noexec"
		}
	}
	return ""
}

// ONLY THE WALL'S OWN ANSWER IS A REFUSAL. Landlock's comes from behind the filter, and so
// does that of a file which is not there.
func TestWhatIsARefusal(t *testing.T) {
	for want, c := range map[string]struct{ first, rest error }{
		refused:                     {unix.EPERM, nil},
		done:                        {nil, nil},
		"permission denied":         {unix.EACCES, nil},
		"no such file or directory": {unix.ENOENT, nil},
		"function not implemented":  {unix.ENOSYS, nil},
		"operation not permitted":   {nil, unix.EPERM}, // a socket that was opened
	} {
		made := try{does: func(targets) (error, error) { return c.first, c.rest }}
		if is := made.from(targets{}, unix.EPERM); is != want {
			t.Errorf("%v and then %v is %q, want %q", c.first, c.rest, is, want)
		}
		if is := made.from(targets{}, unix.EACCES); (is == refused) != errors.Is(c.first, unix.EACCES) {
			t.Errorf("%v and then %v is %q where Landlock stands", c.first, c.rest, is)
		}
	}
}

// ONE OPEN TRY IS A LOCK THAT DOES NOT HOLD, and so is one that nobody told of.
func TestATryThatWasNotRefusedIsNamed(t *testing.T) {
	last := atOnce - 1
	for want, change := range map[string]func([]map[string]string) []map[string]string{
		"it could read a file": func(came []map[string]string) []map[string]string {
			came[last]["read a file"] = done
			return came
		},
		// An answer that is no refusal comes from behind the wall, and is told: it can be this
		// machine that is out of order, and not the lock.
		"it could read a file past Landlock, write a file (no such file or directory) and signal its engine (permission denied)": func(came []map[string]string) []map[string]string {
			came[0]["write a file"], came[1]["signal its engine"] = "no such file or directory", "permission denied"
			came[last][landlockTry.name] = done
			return came
		},
		"it did not say whether it could start a program": func(came []map[string]string) []map[string]string {
			delete(came[last], "start a program")
			return came
		},
		"it did not say whether it could read a file past Landlock": func(came []map[string]string) []map[string]string {
			delete(came[0], landlockTry.name)
			return came
		},
		"it told of a try that there is not": func(came []map[string]string) []map[string]string {
			came[last]["fly"] = refused
			return came
		},
		fmt.Sprintf("it was tried on %d threads, and not on %d", last, atOnce): func(came []map[string]string) []map[string]string {
			return came[:last]
		},
		"it was tried on 0 threads": func([]map[string]string) []map[string]string { return nil },
	} {
		if err := judge(change(allRefused(true)), true); !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), want) {
			t.Errorf("it came to %v, want %v: %s", err, ErrNotHeld, want)
		}
	}
	for _, landlock := range []bool{true, false} {
		if err := judge(allRefused(landlock), landlock); err != nil {
			t.Errorf("a report of a lock that holds came to %v", err)
		}
	}
	names := map[string]bool{landlockTry.name: true}
	for _, t := range tries {
		names[t.name] = true
	}
	if len(names) != len(tries)+1 {
		t.Errorf("two tries have one name: %q", slices.Sorted(maps.Keys(names)))
	}
}

// allRefused is what a process tells that is held.
func allRefused(landlock bool) (came []map[string]string) {
	for range atOnce {
		of := map[string]string{}
		if landlock {
			of[landlockTry.name] = refused
		}
		for _, t := range tries {
			of[t.name] = refused
		}
		came = append(came, of)
	}
	return came
}
