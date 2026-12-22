package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/nativelib"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A SCHEMA ROW RUNS ONLY AS ONE STATEMENT MAKING AN OBJECT OF ITS KIND, read
// as SQLite reads where a statement ends: a `;` in a string, a quoted name, a
// comment or a trigger's body ends none, and anything past the statement, a
// statement of another kind, a TEMP object, a table made AS SELECT (a form
// SQLite never stores), an unclosed quote or comment and a trigger left open
// are refused.
//
// Mutations, each red: let a statement end mid-text; skip the check that the
// text is whole; skip the kind; read through brackets, quotes or comments as
// bare text; take an unclosed one as closed; take a table's AS for its `(`.
func TestASchemaRowRunsOnlyAsOneStatementOfItsKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind, text string
		want       bool
	}{
		{"table", "CREATE TABLE t(a)", true},
		{"table", "CREATE TABLE IF NOT EXISTS main.\"t\" (a)", true},
		{"table", "CREATE TABLE if(a)", true},
		{"table", "create table \"x;y\"(a DEFAULT ';', `b;` /* ; */ -- ;\n)", true},
		{"table", "CREATE TABLE [a;b](c)", true},
		{"table", "CREATE TABLE t(a) -- the end", true},
		{"index", "CREATE INDEX i ON t(a)", true},
		{"index", "CREATE UNIQUE INDEX i ON t(a)", true},
		{"view", "CREATE VIEW v AS SELECT ';' FROM t", true},
		{"trigger", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT CASE WHEN 1 THEN 2 END; DELETE FROM t; END", true},
		{"table", "CREATE TABLE t(a); VACUUM INTO '/elsewhere'", false},
		{"table", "CREATE TABLE t(a);", false},
		{"table", ";CREATE TABLE t(a)", false},
		{"trigger", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1; END; ATTACH '/elsewhere' AS y", false},
		{"trigger", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1;", false},
		{"table", "VACUUM INTO '/elsewhere'", false},
		{"table", "CREATE INDEX i ON t(a)", false},
		{"index", "CREATE TABLE t(a)", false},
		{"table", "CREATE TEMP TABLE t(a)", false},
		{"table", "EXPLAIN CREATE TABLE t(a)", false},
		{"view", "CREATE VIEW v AS SELECT 'a", false},
		{"table", "CREATE TABLE t(a) /* ;", false},
		{"table", "CREATE TABLE [t(a)", false},
		{"sequence", "CREATE TABLE t(a)", false},
		{"table", "CREATE TABLE t AS SELECT 1", false},
		{"table", "CREATE TABLE \"a(\" AS SELECT 1", false},
		{"table", "CREATE TABLE main.t AS SELECT 1", false},
		{"table", "CREATE TABLE IF NOT EXISTS t AS SELECT 1", false},
		{"table", "CREATE TABLE", false},
	} {
		if got := oneStatementOf(c.kind, c.text); got != c.want {
			t.Errorf("%q as a %s: one statement of its kind %v, want %v", c.text, c.kind, got, c.want)
		}
	}
}

// forgedStore is the fixture name with its placeholder path (gen.py's PATH)
// put to out, at the same length, so its record still reads.
func forgedStore(t *testing.T, name, out string) string {
	t.Helper()
	const placeholder = 200
	if len(out) > placeholder {
		t.Fatalf("a path of %d bytes does not fit the fixture's %d", len(out), placeholder)
	}
	padded := strings.Repeat("/", placeholder-len(out)) + out
	return strings.ReplaceAll(storeFixture(t, name), strings.Repeat("P", placeholder), padded)
}

// A STORE'S SCHEMA REACHES NO OTHER FILE: a row carrying a second statement
// (a VACUUM INTO, an ATTACH), a row that is no CREATE, a table made AS SELECT
// (which the pinned driver will not open, and the kind check refuses should
// one do so) and a CHECK loading an extension each refuse the store, and
// nothing is written where they name.
//
// Mutation, red: run a schema row without its one-statement check.
func TestAStoreWhoseSchemaReachesAnotherFileIsRefused(t *testing.T) {
	t.Parallel()
	for fixture, says := range map[string]string{
		"tail-vacuum.store":     "is not one statement making a table",
		"tail-attach.store":     "is not one statement making a table",
		"kind-vacuum.store":     "is not kept",
		"table-as-select.store": "is not kept",
		"check-extension.store": "extension",
	} {
		out := filepath.Join(t.TempDir(), "elsewhere.db")
		_, _, err := scrubbedStores(t, []tarMember{storeFile("x.db", forgedStore(t, fixture, out))},
			[]string{storeValue}, &storeRoom{}, nil)
		if err == nil || !errors.Is(err, errRedaction) || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: the scrub ended %v, want a refusal saying %q", fixture, err, says)
		}
		if _, statErr := os.Stat(out); statErr == nil {
			t.Errorf("%s: its schema wrote %s", fixture, out)
		}
	}
}

// childRebuilt is the fixture name rebuilt by the child under l, and the
// largest file it left.
func childRebuilt(t *testing.T, name string, l storeRebuildLimits) (largest int64, err error) {
	t.Helper()
	e := &asideStore{name: "x.db", dir: t.TempDir()}
	if err := os.WriteFile(e.storePath(), []byte(storeFixture(t, name)), 0o600); err != nil {
		t.Fatal(err)
	}
	err = rebuildInChild(t.Context(), e, l, newScrubber([]string{storeValue}))
	return max(fileBytes(e.copyPath()), fileBytes(e.copyPath()+storeLogSuffix)), err
}

// A BOMB IN A STORE'S SCHEMA ENDS THE CHILD, NEVER THE ENGINE: a CHECK taking
// half a gigabyte ends the child on its own allocation's failure once it
// passes the child's data ([holdData]), the store refused by its name and
// size, and is kept where that data holds it, or where no data limit is held
// (macOS); a CHECK taking CPU time row by row is refused at its life where its
// CPU time is longer ([TestARebuildPastItsCPUTimeDiesByKillAndIsRefusedForIt]
// has its CPU time); a copy past its room is refused, no file of it written
// past it, by the copy's count between rows, and by the child's file-size
// limit within a row whose one statement passes the room before the count.
//
// Mutations, each red: set no data limit on Linux; give the child no life;
// set no file-size limit.
func TestABombInAStoresSchemaEndsTheChildNotTheEngine(t *testing.T) {
	t.Parallel()
	limits := func(room int64, data uint64, cpu, life time.Duration) storeRebuildLimits {
		return storeRebuildLimits{room: room, dataBytes: data, cpu: cpu, life: life}
	}
	for _, c := range []struct {
		name, fixture string
		l             storeRebuildLimits
		says          string
	}{
		{"rows past its life", "check-cpu.store", limits(8<<20, 1<<30, time.Hour, 2*time.Second),
			"ran past the 2s"},
		{"a copy past its room", "agy-1.5.30.store", limits(16<<10, 1<<30, time.Minute, time.Minute),
			"its rebuild holds for them"},
		{"a row past its room", "big-row.store", limits(16<<10, 1<<30, time.Minute, time.Minute),
			"its copy or the copy's log would pass the 16384 bytes its rebuild holds for them"},
	} {
		largest, err := childRebuilt(t, c.fixture, c.l)
		if err == nil || !errors.Is(err, errRedaction) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: the child ended %v, want a refusal saying %q", c.name, err, c.says)
		}
		if largest > c.l.room {
			t.Errorf("%s: the child wrote a file of %d bytes, past its room of %d", c.name, largest, c.l.room)
		}
	}
	pastData := fmt.Sprintf("x.db is not kept: its rebuild, of %d bytes with its log, ended without an answer",
		len(storeFixture(t, "check-memory.store")))
	_, err := childRebuilt(t, "check-memory.store", limits(8<<20, 256<<20, time.Minute, time.Minute))
	switch {
	case rebuildHoldsData && (err == nil || !errors.Is(err, errRedaction) || !strings.Contains(err.Error(), pastData)):
		t.Errorf("half a gigabyte past the data: the child ended %v, want a refusal saying %q", err, pastData)
	case !rebuildHoldsData && err != nil:
		t.Errorf("half a gigabyte past a data limit this system holds no process to: %v, want the store kept",
			err)
	}
	if _, err := childRebuilt(t, "check-memory.store", limits(8<<20, 1<<30, time.Minute, time.Minute)); err != nil {
		t.Errorf("half a gigabyte within the data: %v, want the store kept", err)
	}
}

// A REBUILD PAST ITS CPU TIME DIES BY SIGKILL, AND ITS STORE IS REFUSED FOR
// IT, on Linux and macOS alike: Linux's kernel kills it at its hard limit, a
// grace past its CPU time; macOS's sends it one SIGXCPU there and never kills,
// so it kills itself on that ([killOnCPULimit]). Its life here ends it by
// SIGTERM, so a child that outlives its CPU time dies by no SIGKILL, and the
// engine reads the death as its CPU time's end either way.
//
// Mutations, each red: set no CPU limit; on macOS, kill nothing on SIGXCPU,
// and the child spins on, to its end or its life.
func TestARebuildPastItsCPUTimeDiesByKillAndIsRefusedForIt(t *testing.T) {
	t.Parallel()
	l := storeRebuildLimits{room: 8 << 20, dataBytes: 1 << 30, cpu: 2 * time.Second, life: time.Minute}
	e := &asideStore{name: "x.db", dir: t.TempDir()}
	if err := os.WriteFile(e.storePath(), []byte(storeFixture(t, "check-cpu.store")), 0o600); err != nil {
		t.Fatal(err)
	}
	req, err := json.Marshal(storeRebuildRequest{Dir: e.dir, Name: e.name, Room: l.room, DataBytes: l.dataBytes,
		CPUSeconds: uint64(l.cpu / time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithTimeout(t.Context(), l.life)
	defer cancel()
	cmd := storeRebuildCmd(life, e.dir)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Stdin = bytes.NewReader(req)
	out, runErr := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatalf("starting the child: %v", runErr)
	}
	status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	used := cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	if !status.Signaled() || status.Signal() != syscall.SIGKILL || used < l.cpu {
		t.Errorf("a rebuild spinning past its %s of CPU time ended %v after %s of it (%q), want killed by "+
			"SIGKILL past it", l.cpu, runErr, used, out)
	}
	if _, err := childRebuilt(t, "check-cpu.store", l); err == nil || !errors.Is(err, errRedaction) ||
		!strings.Contains(err.Error(), "ran past the 2s of CPU time") {
		t.Errorf("the engine read the death as %v, want the store refused as past its 2s of CPU time", err)
	}
}

// cpuSignalEnv marks this test binary run again as a child that kills itself
// on SIGXCPU ([TestARebuildKillsItselfOnItsCPULimitsSignal]).
const cpuSignalEnv = "CREWLET_TEST_REBUILD_CPU_SIGNAL"

// A REBUILD KILLS ITSELF BY SIGKILL ON ITS CPU LIMIT'S SIGNAL, the death
// Linux's kernel gives one at its hard limit, which macOS's never gives
// ([holdCPU]): the case sends the signal itself, so it runs on either.
//
// Mutation: install no handler, and the child, which the Go runtime keeps
// alive through SIGXCPU, ends at its own test timeout instead.
func TestARebuildKillsItselfOnItsCPULimitsSignal(t *testing.T) {
	if os.Getenv(cpuSignalEnv) != "" {
		killOnCPULimit()
		fmt.Println("READY")
		_, _ = io.Copy(io.Discard, os.Stdin) // until it is killed: the case holds stdin open
		return
	}
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), sandbox.SelfExe(),
		"-test.run=^TestARebuildKillsItselfOnItsCPULimitsSignal$", "-test.timeout=1m")
	cmd.Env = append(os.Environ(), cpuSignalEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, readErr := bufio.NewReader(stdout).ReadString('\n')
	if readErr != nil || ready != "READY\n" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("the child said %q (%v), want READY", ready, readErr)
	}
	if err := cmd.Process.Signal(syscall.SIGXCPU); err != nil {
		t.Fatal(err)
	}
	rest, _ := io.ReadAll(stdout)
	err = cmd.Wait()
	status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Errorf("a child sent SIGXCPU ended %v (%q), want killed by SIGKILL", err, rest)
	}
}

// THE CHILD IS THIS VERY BINARY, HANDED NOTHING OF THE ENGINE'S ENVIRONMENT
// but its mark, its GOMAXPROCS and where the driver's library is cached, and
// runs in the store's own directory: an upgrade that replaced the binary's
// file runs no other version as its child, and a value the scrub takes out
// rides only its request, never its environment or arguments.
//
// Mutations, each red: start os.Executable; leave GOMAXPROCS unpinned.
func TestAStoresRebuildIsHandedNoEnvironmentOfTheEngines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cmd := storeRebuildCmd(t.Context(), dir)
	if cmd.Path != sandbox.SelfExe() {
		t.Errorf("the child is %s, want this binary as %s", cmd.Path, sandbox.SelfExe())
	}
	want := []string{storeRebuildMarker + "=1", "GOMAXPROCS=2", nativelib.CacheEnv + "=" + nativelib.CacheRoot()}
	if !slices.Equal(cmd.Env, want) {
		t.Errorf("the child's environment is %q, want %q", cmd.Env, want)
	}
	if cmd.Dir != dir || !slices.Equal(cmd.Args[1:], []string{storeRebuildCommand}) {
		t.Errorf("the child runs %q in %s, want %q in %s", cmd.Args[1:], cmd.Dir, storeRebuildCommand, dir)
	}
	var out bytes.Buffer
	if err := runStoreRebuild([]string{"x"}, strings.NewReader("{}"), &out); err == nil || out.Len() != 0 {
		t.Errorf("a child given an argument ran: %v, %q", err, out.String())
	}
}

// fileSizeLimitEnv marks this test binary run again as a child that writes
// past its file-size limit
// ([TestAWritePastTheFileSizeLimitLeavesItsFileAtTheLimit]).
const fileSizeLimitEnv = "CREWLET_TEST_REBUILD_FILE_SIZE_LIMIT"

// A WRITE PAST THE FILE-SIZE LIMIT LEAVES ITS FILE AT THE LIMIT, AND ENDS
// NOTHING, on Linux and macOS alike: the kernel writes up to the limit and
// refuses the rest with EFBIG, its SIGXFSZ ignored at the kernel, so no
// handler runs. A rebuild's log is written in order, so a log refused stands
// at its room, which a rebuild past its room is told by ([rebuild.refused]).
// The child holds itself as a rebuild does ([holdFileSize]) and writes as the
// driver does, by pwrite.
//
// Mutation: hold the file size without ignoring SIGXFSZ, and the child says
// it is handled.
func TestAWritePastTheFileSizeLimitLeavesItsFileAtTheLimit(t *testing.T) {
	if os.Getenv(fileSizeLimitEnv) != "" {
		fmt.Println(fileSizeLimitChild())
		return
	}
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), sandbox.SelfExe(),
		"-test.run=^TestAWritePastTheFileSizeLimitLeavesItsFileAtTheLimit$", "-test.timeout=1m")
	cmd.Env = append(os.Environ(), fileSizeLimitEnv+"="+t.TempDir())
	out, err := cmd.Output()
	if want := "at the limit\n"; err != nil || !strings.HasPrefix(string(out), want) {
		t.Errorf("the child said %q (%v), want %q", out, err, want)
	}
}

// fileSizeLimitChild is the case's child: under a limit of one page, a write
// across the limit and one at it are each refused with the file at the limit,
// and a write within it is not.
func fileSizeLimitChild() string {
	page := int64(os.Getpagesize())
	if err := holdFileSize(uint64(page)); err != nil {
		return err.Error()
	}
	if ignored, err := fileSizeSignalIgnored(); err != nil || !ignored {
		return fmt.Sprintf("SIGXFSZ is handled (%v), want it ignored", err)
	}
	f, err := os.Create(filepath.Join(os.Getenv(fileSizeLimitEnv), "f"))
	if err != nil {
		return err.Error()
	}
	defer func() { _ = f.Close() }()
	for _, w := range []struct {
		name    string
		at, len int64
	}{{"across the limit", page / 2, page}, {"at the limit", page, 1}} {
		_, err := f.WriteAt(make([]byte, w.len), w.at)
		if size := fileBytes(f.Name()); !errors.Is(err, syscall.EFBIG) || size != page {
			return fmt.Sprintf("a write %s came to %v, its file at %d, want EFBIG and the file at %d", w.name,
				err, size, page)
		}
	}
	if _, err := f.WriteAt(make([]byte, page), 0); err != nil {
		return fmt.Sprintf("a write within the limit: %v", err)
	}
	return "at the limit"
}

// A VOLUME'S REFUSAL UNDER A REBUILD IS THE NODE'S, NOT THE STORE'S: full, at
// its quota or read-only. The store marks each its errno (internal/store's
// volume mark); the copy hands it on unrefused, even with its log at the room,
// the child answers it apart, and the engine returns the same errno, as the
// take's other writes to that volume meet it, never as the store's refusal.
// Words alone would say "its rebuild failed" and refuse a store nothing was
// wrong with.
//
// Mutations, each red: drop the copy's arm for it, an errno from
// [copyVolumeErrno], the answer's word, or its errno.
func TestAVolumesRefusalUnderARebuildIsTheNodesNotTheStores(t *testing.T) {
	t.Parallel()
	const room = 16 << 10
	r := &rebuild{e: &asideStore{name: "x.db", dir: t.TempDir()}, room: room, held: room}
	if err := os.WriteFile(r.e.copyPath()+storeLogSuffix, make([]byte, room), 0o600); err != nil {
		t.Fatal(err)
	}
	copied := func(errno syscall.Errno) error {
		marked := fmt.Errorf("store: the volume holding /v refused it: %w",
			errors.Join(errno, errors.New("turso: error: I/O error (pwritev)")))
		err := r.refused(fmt.Errorf("%q: %w", "INSERT", marked))
		if !errors.Is(err, errno) || errors.Is(err, errRedaction) {
			t.Fatalf("a copy its volume refused (%v) came to %v, want that handed on unrefused", errno, err)
		}
		return fmt.Errorf("executor: copy table t: %w", err)
	}
	for name, c := range map[string]struct {
		err     error
		errno   syscall.Errno
		refusal string
	}{
		"a full volume":      {err: copied(syscall.ENOSPC), errno: syscall.ENOSPC},
		"a quota spent":      {err: copied(syscall.EDQUOT), errno: syscall.EDQUOT},
		"a read-only volume": {err: copied(syscall.EROFS), errno: syscall.EROFS},
		"a refusal":          {err: errStoreRefused("x.db", "it is no SQLite file"), refusal: "it is no SQLite file"},
		"another failure":    {err: errors.New("open copy: permission denied"), refusal: "its rebuild failed"},
	} {
		line, err := json.Marshal(storeRebuildAnswerOf(c.err))
		if err != nil {
			t.Fatal(err)
		}
		answer, read := readStoreRebuildAnswer(line)
		if !read {
			t.Fatalf("%s: the child's own answer %s was not read", name, line)
		}
		got := answer.err("x.db", scrubberOf(nil))
		if errno := copyVolumeErrno(got); errno != c.errno || errors.Is(got, errRedaction) != (c.errno == 0) ||
			!strings.Contains(got.Error(), "x.db") || !strings.Contains(got.Error(), c.refusal) {
			t.Errorf("%s: the child's answer %s came to %v, want errno %d naming the store, or its refusal %q",
				name, line, got, c.errno, c.refusal)
		}
	}
}

// A COPY IS REBUILT ONLY WHERE ITS CHILD SAYS SO IN A FORM THIS BUILD READS.
// The child can be a newer build (macOS, upgraded in place), whose answer may
// name what this one does not know: read short, it would pass a copy half
// written as rebuilt. An unknown member, no outcome, two of them, a second
// value, or a volume's refusal by an errno of no volume's are each unread.
//
// Mutations, each red: allow unknown members, take any answer or no outcome
// for one, stop at the first value, or skip the errno's check.
func TestACopyIsRebuiltOnlyWhereItsChildSaysSo(t *testing.T) {
	t.Parallel()
	written, err := json.Marshal(storeRebuildAnswerOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if answer, read := readStoreRebuildAnswer(written); !read || answer.err("x.db", scrubberOf(nil)) != nil {
		t.Errorf("a copy written, answered as %s, came to %+v (read %v), want it rebuilt", written, answer, read)
	}
	for name, line := range map[string]string{
		"an unknown member":                 `{"half_written":"its log was left out"}`,
		"an unknown member beside success":  `{"rebuilt":true,"half_written":"its log was left out"}`,
		"an empty answer":                   `{}`,
		"success beside a refusal":          `{"rebuilt":true,"refused":"it is no SQLite file"}`,
		"a volume's refusal by no errno":    `{"volume":"the disk is full"}`,
		"a volume's refusal by another's":   fmt.Sprintf(`{"volume":"no such file","volume_errno":%d}`, syscall.ENOENT),
		"an errno beside no volume's words": fmt.Sprintf(`{"rebuilt":true,"volume_errno":%d}`, syscall.ENOSPC),
		"two values":                        `{"rebuilt":true}{"half_written":"its log was left out"}`,
		"no JSON":                           `rebuilt`,
	} {
		if answer, read := readStoreRebuildAnswer([]byte(line)); read {
			t.Errorf("%s: %s was read as %+v, want it unread", name, line, answer)
		}
	}
}
