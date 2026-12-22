package executor_test

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/imagetest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// recordedRun is a harness whose record the engine opens, and where the record
// of one session of it stands.
type recordedRun struct {
	harness interface {
		executor.Harness
		Pack(paths executor.Paths, session, staged, dest string, working bool) string
	}
	release, session string
	records          func(p executor.Paths) string // the records directory
	at               string                        // the record below it
	beside           string                        // a file a pack takes beside it
	usage            func(i int) string
}

// recordedRuns is every harness whose record the engine opens.
var recordedRuns = []recordedRun{
	{executor.Codex{}, "0.171.0", "01a20234-134e-7863-9e8a-c27a2841f355", executor.Paths.CodexSessions,
		"2026/11/22/rollout-2026-11-22T07-41-37-01a20234-134e-7863-9e8a-c27a2841f355.jsonl", "", codexUsageRecord},
	{executor.Copilot{}, "1.0.129", "ffffffff-ffff-4fff-8fff-000000000301",
		func(p executor.Paths) string { return p.CopilotHome() + "/session-state" },
		"ffffffff-ffff-4fff-8fff-000000000301/events.jsonl", "", copilotUsage},
	{executor.Kimi{}, "2.7.2", "session_6752b286-da65-4fa6-b177-7c428c2282fe", executor.Paths.KimiSessions,
		"wd_workspace_0123456789ab/session_6752b286-da65-4fa6-b177-7c428c2282fe/agents/main/wire.jsonl",
		"wd_workspace_0123456789ab/session_6752b286-da65-4fa6-b177-7c428c2282fe/state.json", func(i int) string {
			return fmt.Sprintf(`{"type":"usage.record","agentId":"main","usage":{"inputOther":%d,"output":1},"usageScope":"turn"}`, i)
		}},
}

// A RECORDS DIRECTORY KEPT AS A LINK IS READ AS ITS CONTAINER HOLDS IT, never as
// this host does: on a real container, each harness whose record the engine
// opens keeps its records directory as a link to an absolute path that holds
// one session in the container and another version of it here. What its script
// counts of the run's spend, the session it packs and the summary the engine
// reads are the container's, exactly as a plain directory of the same bytes
// gives them. Before each read this process finds, at the link's own path here,
// a file it can read and other bytes in it.
//
// Mutation: open or resolve a record on this host, or enter no link at the
// records directory, and a row goes red.
func TestARecordsDirectoryIsReadAsARealContainerHoldsIt(t *testing.T) {
	t.Parallel()
	runtime := imagetest.Require(t)
	image := imagetest.SandboxImage()
	imagetest.Pull(t, image)
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Container, StateDir: shortDir(t),
		Image: image, Runtime: runtime})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	for _, c := range recordedRuns {
		t.Run(c.harness.Name(), func(t *testing.T) {
			t.Parallel()
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			closedWith(t, box)
			ofBox, ofHost := c.texts(t)
			want := c.read(t, directHomeBox(t), ofBox, "", func() {})

			// ONE PATH, TWO FILES: here, and in the container's own /tmp.
			target := filepath.Join(shortDir(t), "records")
			here := filepath.Join(target, c.at)
			plantFile(t, here, ofHost)
			got := c.read(t, box, ofBox, target, func() {
				t.Helper()
				if own := hostFile(t, here); own != ofHost || own == ofBox {
					t.Fatalf("this host holds %d bytes at %s, want its own %d, so the case shows nothing", len(own), here, len(ofHost))
				}
			})
			if got.spent != want.spent {
				t.Errorf("the script read the run's spend as %.2000q, want the container's own %.2000q", got.spent, want.spent)
			}
			if got.summary != want.summary {
				t.Errorf("the record's summary reads %+v, want the container's own %+v", got.summary, want.summary)
			}
			if got.packed != ofBox {
				t.Errorf("the pack holds a record of %d bytes, this host's own summary in it %v; want the container's own %d",
					len(got.packed), strings.Contains(got.packed, hostsOwn), len(ofBox))
			}
		})
	}
}

// texts is the run's record as its box holds it and as this host does: another
// summary and another spend.
func (c recordedRun) texts(t *testing.T) (box, host string) {
	t.Helper()
	row := linkedRunners[c.harness.Name()]
	fixture := strings.TrimSuffix(fixtureText(t, row.record), "\n") + "\n"
	hosts := strings.ReplaceAll(fixture, row.summary, hostsOwn)
	if hosts == fixture {
		t.Fatalf("the record holds no %q, so this case shows nothing", row.summary)
	}
	return fixture + c.usage(boxSpend) + "\n", hosts + c.usage(hostSpend) + "\n"
}

// The spend of the box's record and of this host's.
const boxSpend, hostSpend = 424242, 313131

// recordReads is what a box's record was read as.
type recordReads struct {
	spent   string // what its script printed of the run's spend
	summary sandbox.ThreadSummary
	packed  string // the record as its pack holds it
}

// read lays text in box as the record of c's run, in a plain records directory
// or, where target names one, in target and linked to it, and reads it all
// three ways, calling before ahead of each.
func (c recordedRun) read(t *testing.T, box sandbox.Sandbox, text, target string, before func()) recordReads {
	t.Helper()
	q := shellword.Quote
	runner, p := executor.New(c.harness), executor.PathsFor(box)
	if err := runner.Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	run := func(what, script string) string {
		t.Helper()
		res, err := box.Exec(t.Context(), script, sandbox.ExecOptions{})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%s: %v, exit %d: %s", what, err, res.ExitCode, res.Stderr)
		}
		return res.Stdout
	}
	link := c.records(p)
	if target == "" {
		target = link
	} else {
		run("linking the records", "mkdir -p "+q(path.Dir(link))+" "+q(target)+" && ln -s "+q(target)+" "+q(link))
	}
	staged := p.WorkDir() + "/the-record"
	if err := box.WriteFile(t.Context(), staged, []byte(text)); err != nil {
		t.Fatal(err)
	}
	record := target + "/" + c.at
	lay := "mkdir -p " + q(path.Dir(record)) + " && cp " + q(staged) + " " + q(record) + "\n"
	if c.beside != "" {
		lay += "echo '{}' > " + q(target+"/"+c.beside) + "\n"
	}

	var got recordReads
	start, end := executor.RecordParts(t, c.harness, p, c.session)
	before()
	got.spent = run("the script's record parts", "cd "+q(p.Home)+"\n"+start+lay+end)
	if !strings.Contains(got.spent, strconv.Itoa(boxSpend)) || strings.Contains(got.spent, "crewlet.record_unread") {
		t.Errorf("the script read the run's spend as %.2000q, want %d in it", got.spent, boxSpend)
	}
	before()
	got.summary = runner.ReadMainThread(t.Context(), box, offTheRecord(c.session, c.release)).Summary
	if want := linkedRunners[c.harness.Name()].summary; !strings.Contains(got.summary.Text, want) {
		t.Errorf("the record's summary reads %+v, want %q in it", got.summary, want)
	}
	before()
	run("the pack", c.harness.Pack(p, c.session, p.SessionPackStaging("a"), p.SessionPackHeld("a"), false))
	got.packed = packedRecord(t, box, p.SessionPackHeld("a"), linkedRunners[c.harness.Name()].summary)
	return got
}

// packedRecord is the one file of the gzipped tar at p in box that holds
// summary, or this host's in its place.
func packedRecord(t *testing.T, box sandbox.Sandbox, p, summary string) string {
	t.Helper()
	body, err := box.OpenFile(t.Context(), p)
	if err != nil {
		t.Fatalf("opening the pack: %v", err)
	}
	defer func() { _ = body.Close() }()
	var names, found []string
	eachPacked(t, body, func(h *tar.Header, text string) {
		names = append(names, h.Name)
		if strings.Contains(text, summary) || strings.Contains(text, hostsOwn) {
			found = append(found, text)
		}
	})
	if len(found) != 1 {
		t.Fatalf("%d files of the pack hold the record's summary, want one: %q", len(found), names)
	}
	return found[0]
}

// eachPacked calls each with every member of the gzipped tar packed.
func eachPacked(t *testing.T, packed io.Reader, each func(h *tar.Header, text string)) {
	t.Helper()
	unzipped, err := gzip.NewReader(packed)
	if err != nil {
		t.Fatalf("the archive: %v", err)
	}
	for files := tar.NewReader(unzipped); ; {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("the archive: %v", err)
		}
		text, err := io.ReadAll(files)
		if err != nil {
			t.Fatalf("the archive: %v", err)
		}
		each(h, string(text))
	}
}
