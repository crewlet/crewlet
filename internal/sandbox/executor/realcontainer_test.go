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

// A RECORDS DIRECTORY KEPT AS A LINK IS READ AS ITS CONTAINER HOLDS IT, never as
// this host does: on a real container, each harness whose record the engine
// opens keeps its records directory as a link to an absolute path that holds
// one session in the container and another version of it here. What its script
// counts of the run's spend, the session it packs and the summary the engine
// reads are all the container's.
//
// Mutation: open or resolve a record on this host, or enter no link at the
// records directory, and a row goes red.
func TestARecordsDirectoryIsReadAsARealContainerHoldsIt(t *testing.T) {
	t.Parallel()
	runtime := imagetest.Require(t)
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Container, StateDir: shortDir(t),
		Image: "alpine:3.24.1", Runtime: runtime}) // the image internal/e2e's sandboxImage pins
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	const boxSpend, hostSpend = 424242, 313131
	for _, c := range []struct {
		harness interface {
			executor.Harness
			Pack(paths executor.Paths, session, staged, dest string, working bool) string
		}
		release, session string
		records          func(p executor.Paths) string // the records directory
		at               string                        // the record below it
		beside           string                        // a file a pack takes beside it
		usage            func(i int) string
	}{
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
	} {
		t.Run(c.harness.Name(), func(t *testing.T) {
			t.Parallel()
			q := shellword.Quote
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			closedWith(t, box)
			runner, p := executor.New(c.harness), executor.PathsFor(box)
			if err := runner.Install(t.Context(), box); err != nil {
				t.Fatalf("Install: %v", err)
			}
			summary := linkedRunners[c.harness.Name()].summary
			fixture := strings.TrimSuffix(fixtureText(t, linkedRunners[c.harness.Name()].record), "\n") + "\n"
			hosts := strings.ReplaceAll(fixture, summary, hostsOwn)
			if hosts == fixture {
				t.Fatalf("the record holds no %q, so this case shows nothing", summary)
			}

			// ONE PATH, TWO FILES: here, and in the container's own /tmp.
			target := filepath.Join(shortDir(t), "records")
			plantFile(t, filepath.Join(target, c.at), hosts+c.usage(hostSpend)+"\n")
			staged := p.WorkDir() + "/the-record"
			if err := box.WriteFile(t.Context(), staged, []byte(fixture+c.usage(boxSpend)+"\n")); err != nil {
				t.Fatal(err)
			}
			link := c.records(p)
			record := target + "/" + c.at
			lay := "mkdir -p " + q(path.Dir(record)) + " && cp " + q(staged) + " " + q(record) + "\n"
			if c.beside != "" {
				lay += "echo '{}' > " + q(target+"/"+c.beside) + "\n"
			}
			run := func(t *testing.T, what, script string) string {
				t.Helper()
				res, err := box.Exec(t.Context(), script, sandbox.ExecOptions{})
				if err != nil || res.ExitCode != 0 {
					t.Fatalf("%s: %v, exit %d: %s", what, err, res.ExitCode, res.Stderr)
				}
				return res.Stdout
			}
			run(t, "linking the records", "mkdir -p "+q(path.Dir(link))+" "+q(target)+" && ln -s "+q(target)+" "+q(link))

			before, after := executor.RecordParts(t, c.harness, p, c.session)
			spent := run(t, "the script's record parts", "cd "+q(p.Home)+"\n"+before+lay+after)
			if !strings.Contains(spent, strconv.Itoa(boxSpend)) || strings.Contains(spent, strconv.Itoa(hostSpend)) ||
				strings.Contains(spent, "crewlet.record_unread") {
				t.Errorf("the script read the run's spend as %.2000q, want the container's own %d", spent, boxSpend)
			}

			got := runner.ReadMainThread(t.Context(), box, offTheRecord(c.session, c.release))
			if !strings.Contains(got.Summary.Text, summary) || strings.Contains(got.Summary.Text, hostsOwn) {
				t.Errorf("the record's summary reads %+v, want the container's own %q", got.Summary, summary)
			}

			run(t, "the pack", c.harness.Pack(p, c.session, p.SessionPackStaging("a"), p.SessionPackHeld("a"), false))
			packed := packedText(t, box, p.SessionPackHeld("a"))
			if !strings.Contains(packed, summary) || strings.Contains(packed, hostsOwn) {
				t.Errorf("the pack holds %d bytes, with the container's own summary %v and this host's %v; want the first alone",
					len(packed), strings.Contains(packed, summary), strings.Contains(packed, hostsOwn))
			}
		})
	}
}

// packedText is every file of the gzipped tar at p in box, joined.
func packedText(t *testing.T, box sandbox.Sandbox, p string) string {
	t.Helper()
	body, err := box.OpenFile(t.Context(), p)
	if err != nil {
		t.Fatalf("opening the pack: %v", err)
	}
	defer func() { _ = body.Close() }()
	unzipped, err := gzip.NewReader(body)
	if err != nil {
		t.Fatalf("the pack: %v", err)
	}
	var all strings.Builder
	for files := tar.NewReader(unzipped); ; {
		if _, err := files.Next(); errors.Is(err, io.EOF) {
			return all.String()
		} else if err != nil {
			t.Fatalf("the pack: %v", err)
		}
		if _, err := io.Copy(&all, files); err != nil { //nolint:gosec // the case's own archive
			t.Fatalf("the pack: %v", err)
		}
	}
}
