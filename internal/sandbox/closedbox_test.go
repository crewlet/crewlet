package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// closedRuntime is a container cell whose runtime does what each script says for its
// verb, holding its image unless one says otherwise, and calls the arguments of each
// call so far. In a script, $NOTES is a directory of its own.
func closedRuntime(t *testing.T, scripts map[string]string) (l *Local, notes string, calls func() [][]string) {
	t.Helper()
	notes = t.TempDir()
	var cases strings.Builder
	if scripts["image"] == "" {
		cases.WriteString("image)\necho null\n;;\n")
	}
	for verb, script := range scripts {
		cases.WriteString(verb + ")\n" + script + "\n;;\n")
	}
	path := filepath.Join(t.TempDir(), "docker")
	writeExecutable(t, path, "#!/bin/sh\nNOTES='"+notes+"'\n"+
		`{ for arg; do printf '%s\0' "$arg"; done; printf '\n'; } >> "$NOTES/calls"`+"\n"+
		"case $1 in\n"+cases.String()+"esac\n")
	l = &Local{opts: LocalOptions{Placement: Container, Image: "img"}, cli: containerCLI{path: path}}
	return l, notes, func() [][]string {
		raw, err := os.ReadFile(filepath.Join(notes, "calls"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		var out [][]string
		for line := range strings.Lines(string(raw)) {
			out = append(out, strings.Split(strings.TrimSuffix(line, "\x00\n"), "\x00"))
		}
		return out
	}
}

// verbs is what each call was for.
func verbs(calls [][]string) []string {
	var out []string
	for _, call := range calls {
		out = append(out, call[0])
	}
	return out
}

// valuesOf is what argv gives a flag, each time it does.
func valuesOf(argv []string, flag string) []string {
	var out []string
	for i, arg := range argv {
		if arg == flag && i+1 < len(argv) {
			out = append(out, argv[i+1])
		}
		if value, ok := strings.CutPrefix(arg, flag+"="); ok {
			out = append(out, value)
		}
	}
	return out
}

var aClosedSpec = ClosedSpec{Dirs: []string{"/a/seat"}, FilesBytes: 7 << 20, MemoryBytes: 9 << 20}

// A CLOSED BOX HAS NOTHING BUT ITS COMMAND, whatever the operator gave the agents'
// boxes: no network, no mount, no variable, no device, no privilege, no room beyond
// its bound, and nothing of what it says is kept.
//
// Mutation: pass run_args or the network on, or drop any flag named here.
func TestAClosedBoxIsGivenNothing(t *testing.T) {
	t.Parallel()
	l, _, calls := closedRuntime(t, map[string]string{"image": `echo '{"/tmp":{},"/var/lib/data/":{},"/a/seat":{}}'`})
	l.opts.Network = "host"
	l.opts.RunArgs = []string{
		"-v", "/:/host", "--mount", "type=bind,src=/etc,dst=/etc", "-e", "KEY=secret", "--env-file=/etc/keys",
		"--privileged", "--device=/dev/sda", "--cap-add", "SYS_ADMIN", "--network=host", "--add-host", "engine:10.0.0.1",
		"--security-opt", "seccomp=unconfined", "--pull=always", "--memory", "64g", "--pid", "host", "--rm=false",
		"--runtime", "runsc", "--platform=linux/arm64", "--user", "0:0", "--cpus=2",
	}
	if err := l.RunClosed(t.Context(), aClosedSpec, []string{"/bin/sh", "-c", "true"}, strings.NewReader(""), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	argv := calls()[1]
	for flag, want := range map[string][]string{
		"--network": {"none"}, "--cap-drop": {"ALL"}, "--security-opt": {"no-new-privileges"}, "--log-driver": {"none"},
		"--pull": {"never"}, "--memory": {"9437184"}, "--memory-swap": {"9437184"}, "--pids-limit": {"1024"},
		"--tmpfs": {
			"/tmp:rw,exec,nosuid,nodev,mode=1777,size=7340032", "/a/seat:rw,exec,nosuid,nodev,mode=1777,size=7340032",
			"/var/lib/data:rw,exec,nosuid,nodev,mode=1777,size=7340032", // a volume of its image's
		},
		"--user": {"10001:10001", "0:0"}, "--runtime": {"runsc"}, "--platform": {"linux/arm64"}, "--cpus": {"2"},
		"--entrypoint": {"/bin/sh"},
	} {
		if got := valuesOf(argv, flag); !slices.Equal(got, want) {
			t.Errorf("%s is %q, want %q", flag, got, want)
		}
	}
	for _, flag := range []string{"--rm", "--read-only", "--interactive", "--init"} {
		if !slices.Contains(argv, flag) {
			t.Errorf("%q has no %s", argv, flag)
		}
	}
	own := []string{"--security-opt", "--memory"} // each with a value of its own, above
	for _, arg := range l.opts.RunArgs[:slices.Index(l.opts.RunArgs, "--runtime")] {
		if name, _, _ := strings.Cut(arg, "="); !slices.Contains(own, name) && slices.Contains(argv, arg) {
			t.Errorf("an agent's %s is in %q", arg, argv)
		}
	}
	if !slices.Equal(argv[len(argv)-3:], []string{"img", "-c", "true"}) {
		t.Errorf("the command line ends in %q", argv[len(argv)-3:])
	}
	if name := valuesOf(argv, "--name"); len(name) != 1 || strings.Contains(name[0], ContainerPrefix) {
		t.Errorf("a closed box is named %q, which an agent's sweep would find", name)
	}
}

// A COMMAND'S STREAMS ARE ITS CALLER'S, and its end the box's: nothing is asked of the
// runtime once it has ended, and one that failed says with what.
func TestAClosedBoxRunsItsCommand(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]string{"0": "", "3": "exit status 3"} {
		l, _, calls := closedRuntime(t, map[string]string{"run": "cat; echo warned >&2; exit " + status})
		var stdout, stderr bytes.Buffer
		err := l.RunClosed(t.Context(), aClosedSpec, []string{"cat"}, strings.NewReader("a question"), &stdout, &stderr)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("a command that exited %s is %v", status, err)
		}
		if stdout.String() != "a question" || stderr.String() != "warned\n" {
			t.Errorf("its caller read %q and %q", stdout.String(), stderr.String())
		}
		if got := verbs(calls()); !slices.Equal(got, []string{"image", "run"}) {
			t.Errorf("a box that ended by itself took %q", got)
		}
	}
}

// NOBODY WAITS FOR AN IMAGE TO BE FETCHED, and a runtime that does not answer is not
// said to lack one.
//
// Mutation: tell an image that is absent by the exit of `image inspect` alone.
func TestAClosedBoxThatIsNotStartedSaysWhy(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct {
		inspect string
		absent  bool
		why     Why
		said    string
		took    []string
	}{
		"docker without the image": {"echo 'Error: No such image: img' >&2; exit 1", true, WhyProviderUnavailable, "", []string{"image"}},
		"podman without the image": {"echo 'Error: img: image not known' >&2; exit 125", true, WhyProviderUnavailable, "", []string{"image"}},
		"a daemon that is down":    {"echo 'Cannot connect to the Docker daemon' >&2; exit 1", false, WhyProviderUnavailable, "", []string{"image"}},
		"an image it won't start":  {"echo '{}'", false, WhyConfiguration, "refused\n", []string{"image", "run"}},
	} {
		l, _, calls := closedRuntime(t, map[string]string{"run": "echo refused >&2; exit 125", "image": want.inspect})
		var stderr bytes.Buffer
		err := l.RunClosed(t.Context(), aClosedSpec, []string{"cat"}, strings.NewReader(""), io.Discard, &stderr)
		if why, _ := WhyOf(err); err == nil || errors.Is(err, ErrImageAbsent) != want.absent || why != want.why {
			t.Errorf("%s: %v, classed %q", name, err, why)
		}
		if stderr.String() != want.said {
			t.Errorf("%s: its caller read %q of why", name, stderr.String())
		}
		if got := verbs(calls()); !slices.Equal(got, want.took) {
			t.Errorf("%s: it took %q", name, got)
		}
	}
}

// AN IMAGE IS FETCHED ONCE, where the machine holds none, and one that could not be says so.
//
// Mutation: pull whatever `image inspect` says.
func TestAClosedBoxsImageIsFetchedWhereItIsAbsent(t *testing.T) {
	t.Parallel()
	absent := `[ -e "$NOTES/pulled" ] && echo sha256:1 || { echo 'No such image: img' >&2; exit 1; }`
	for name, want := range map[string]struct {
		scripts map[string]string
		took    []string
		fails   bool
	}{
		"held":    {map[string]string{"image": "echo sha256:1"}, []string{"image"}, false},
		"absent":  {map[string]string{"image": absent, "pull": `touch "$NOTES/pulled"`}, []string{"image", "pull", "image"}, false},
		"no more": {map[string]string{"image": absent, "pull": "echo 'not found' >&2; exit 1"}, []string{"image", "pull"}, true},
	} {
		l, _, calls := closedRuntime(t, want.scripts)
		if err := l.FetchImage(t.Context()); (err != nil) != want.fails || err != nil && !strings.Contains(err.Error(), "not found") {
			t.Errorf("%s: %v", name, err)
		}
		if got := verbs(calls()); !slices.Equal(got, want.took) {
			t.Errorf("%s: it took %q, want %q", name, got, want.took)
		}
	}
}

// A BOX THAT IS STOPPED ENDS BY ITSELF where its command heeds the end of its stdin,
// its client left to see it out: killed as it makes the box, a client can leave one
// that no removal found, and one that dies because its caller has stopped listening
// leaves its box running.
//
// Mutation: give the client ctx itself, or the caller's own writers.
func TestAStoppedClosedBoxEndsByItself(t *testing.T) {
	t.Parallel()
	l, notes, calls := closedRuntime(t, map[string]string{
		"run": `echo up; cat > "$NOTES/heard"; echo more; echo more >&2; echo ended > "$NOTES/ended"`,
	})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stdin, w := io.Pipe()
	defer func() { _ = w.Close() }()
	err := l.RunClosed(ctx, aClosedSpec, []string{"cat"}, stdin, writerFunc(func([]byte) (int, error) {
		stop()
		_ = w.Close()
		return 0, io.ErrClosedPipe
	}), writerFunc(func([]byte) (int, error) { return 0, io.ErrClosedPipe }))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped box is %v", err)
	}
	if _, err := os.Stat(filepath.Join(notes, "ended")); err != nil {
		t.Errorf("its client was not left to see it out: %v", err)
	}
	if got := verbs(calls()); !slices.Equal(got, []string{"image", "run"}) {
		t.Errorf("it took %q", got)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A BOX THAT DOES NOT HEED IT IS REMOVED BY ITS NAME, since the end of the process
// that asked for it is not the box's own.
//
// Mutation: skip the removal, or kill no client.
func TestAClosedBoxThatStaysIsRemoved(t *testing.T) {
	t.Parallel()
	l, _, calls := closedRuntime(t, map[string]string{"run": `echo up; exec sleep 600`})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	err := l.RunClosed(ctx, aClosedSpec, []string{"sleep"}, strings.NewReader(""), writerFunc(func(p []byte) (int, error) {
		stop()
		return len(p), nil
	}), io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped box is %v", err)
	}
	got := calls()
	if !slices.Equal(verbs(got), []string{"image", "run", "rm"}) {
		t.Fatalf("it took %q", got)
	}
	if name, rm := valuesOf(got[1], "--name"), got[2]; !slices.Contains(rm, "--force") || !slices.Equal(name, rm[len(rm)-1:]) {
		t.Errorf("box %q was removed by %q", name, rm)
	}
}

// A CLIENT THAT WAS KILLED HAS LEFT ITS BOX, which is removed by its name, and one
// that cannot be is said. One that has ended by then is no box left.
//
// Mutation: take a killed client's end for the box's, or any refusal of the runtime
// for a box that is left.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
func TestAClosedBoxWhoseClientWasKilledIsRemoved(t *testing.T) {
	for said, left := range map[string]bool{
		"": false,
		"Error response from daemon: No such container: crewlet-closed-1":                                   false,
		"Error response from daemon: removal of container crewlet-closed-1 is already in progress":          false,
		"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?": true,
	} {
		logs := captureLogs(t)
		remove := "exit 0"
		if said != "" {
			remove = "echo '" + said + "' >&2; exit 1"
		}
		l, _, calls := closedRuntime(t, map[string]string{"run": "kill -9 $$", "rm": remove})
		err := l.RunClosed(t.Context(), aClosedSpec, []string{"cat"}, strings.NewReader(""), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "exit status 137") {
			t.Errorf("a box whose client was killed is %v", err)
		}
		if got := verbs(calls()); !slices.Equal(got, []string{"image", "run", "rm"}) {
			t.Errorf("it took %q", got)
		}
		if told := strings.Contains(logs.String(), "local_sandbox_closed_box_left"); told != left {
			t.Errorf("a runtime that said %q: the box is said to be left: %v, want %v", said, told, left)
		}
	}
}

// A CALLER WHO CANNOT TAKE WHAT A COMMAND SAYS IS TOLD SO, though the command ended
// well.
//
// Mutation: drop the caller's error.
func TestAClosedBoxSaysThatItsWordsWereNotTaken(t *testing.T) {
	t.Parallel()
	full := writerFunc(func([]byte) (int, error) { return 0, io.ErrShortWrite })
	for name, to := range map[string][2]io.Writer{"stdout": {full, io.Discard}, "stderr": {io.Discard, full}} {
		l, _, _ := closedRuntime(t, map[string]string{"run": "echo said; echo warned >&2"})
		if err := l.RunClosed(t.Context(), aClosedSpec, []string{"cat"}, strings.NewReader(""), to[0], to[1]); !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("what it said on %s was not taken, and it is %v", name, err)
		}
	}
}

// ONLY A CONTAINER IS CLOSED, and only one with a bound: a box on the host itself
// has the host's network and files.
func TestWhatIsNoClosedBoxIsRefused(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Local, *ClosedSpec, *[]string){
		"on the host":    func(l *Local, _ *ClosedSpec, _ *[]string) { l.opts.Placement = Direct },
		"no command":     func(_ *Local, _ *ClosedSpec, argv *[]string) { *argv = nil },
		"endless files":  func(_ *Local, s *ClosedSpec, _ *[]string) { s.FilesBytes = 0 },
		"endless memory": func(_ *Local, s *ClosedSpec, _ *[]string) { s.MemoryBytes = 0 },
	} {
		l, _, calls := closedRuntime(t, nil)
		spec, argv := aClosedSpec, []string{"cat"}
		change(l, &spec, &argv)
		if err := l.RunClosed(t.Context(), spec, argv, strings.NewReader(""), io.Discard, io.Discard); err == nil || len(calls()) != 0 {
			t.Errorf("%s: %v, after %q", name, err, calls())
		}
	}
}
