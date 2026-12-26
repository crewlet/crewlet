package harnesscheck

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/harnesscheck/resumes"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
)

const (
	// resumesAtOnce is how many sessions are resumed at a time: a runner has four
	// cores, and one resume keeps about one busy.
	resumesAtOnce = 4
	// resumeWait bounds one resume, which takes a second or two.
	resumeWait = 90 * time.Second
	// resumeDrain is how long a resume's output is read once it has ended or been
	// ended: a child of its own that holds the pipe would hang the check, unnamed.
	resumeDrain = 5 * time.Second
	// resumesNamed is the most differences the report names: a release that changes
	// one step differs on many sessions for one reason.
	resumesNamed = 20
	resumeAsk    = "Go on from here."
	// resumeGiven is a word of the instructions each resume is handed by a directory of
	// its own, as a run of the engine's is (executor's claudeInstructionsSwitch).
	resumeGiven = "whimbrel-in-the-directory"
	// resumesRecord names the file the sessions are written to with this release's
	// requests in them, for a person to read and commit; unset, none is.
	resumesRecord = "CREWLET_CHECK_RECORD"
)

// resumesSessions holds Claude Code to what this build says its resume sends: each
// recorded session, under each set of flags, resumed by the release on PATH, and
// its first request read (internal/harnesscheck/resumes). A difference names the
// release, the session, the flags and which of the two parts it is
// ([resumes.Session.Differs]).
//
// AGAINST THE STAND-IN ALONE, as the harness itself resumes one: no box and no
// runner, since what is held is the harness's step and there are hundreds.
func (f *fact) resumesSessions(t *testing.T) {
	sessions, err := resumes.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) == 0 {
		f.broke("no session is recorded to resume")
		return
	}
	var (
		mu     sync.Mutex
		differ []string
		wait   sync.WaitGroup
		slots  = make(chan struct{}, resumesAtOnce)
	)
	release := cmp.Or(f.check.release, "release unread")
	recorded := slices.Clone(sessions)
	for i, session := range sessions {
		for flags := range resumes.Flags {
			slots <- struct{}{}
			wait.Go(func() {
				defer func() { <-slots }()
				said, held := resumed(t, f.check.rig.model, session, flags)
				if held == "" && session.Resumes() {
					// ONCE MORE, since one start in hundreds failing says nothing
					// of the release.
					said, held = resumed(t, f.check.rig.model, session, flags)
				}
				if held == "" && !session.Resumes() {
					said = nil
				}
				mu.Lock()
				defer mu.Unlock()
				if held != "" {
					recorded[i].Record(release+" "+flags, held)
				}
				for _, words := range said {
					differ = append(differ, fmt.Sprintf("%s, session %q, flags %s: %s",
						release, session.Name, flags, words))
				}
			})
		}
	}
	wait.Wait()
	slices.Sort(differ)
	for i, words := range differ {
		if i == resumesNamed {
			f.broke("%d more like these", len(differ)-i)
			break
		}
		f.broke("%s", words)
	}
	if len(differ) > 0 {
		f.broke("what to do about each part: `go doc ./internal/harnesscheck/resumes`")
	}
	if path := os.Getenv(resumesRecord); path != "" {
		var out bytes.Buffer
		if err = resumes.Write(&out, recorded); err == nil {
			err = os.WriteFile(path, out.Bytes(), 0o600)
		}
		if err != nil {
			t.Fatalf("recording the release: %v", err)
		}
	}
	t.Logf("%d sessions resumed under %d sets of flags", len(sessions), len(resumes.Flags))
}

// resumed is what the resume of session under flags does otherwise than recorded,
// and what its first request held, "" where it made none.
func resumed(t *testing.T, model string, session resumes.Session, flags string) (differs []string, held string) {
	server := wiretest.Serve(t, modelID(model), func(wiretest.Request) wiretest.Reply {
		return wiretest.Reply{Text: "done"}
	})
	home := t.TempDir()
	config := filepath.Join(home, ".claude")
	given := filepath.Join(home, "given")
	seeded := map[string]string{
		filepath.Join(config, "projects", "crewlet", session.ID+".jsonl"): strings.Join(session.Lines, "\n") + "\n",
		filepath.Join(given, "CLAUDE.md"):                                 "The directory's word is " + resumeGiven + ".\n",
	}
	if set := resumes.Flags[flags]; set != nil {
		now := time.Now().UnixMilli()
		raw, err := json.Marshal(map[string]any{"hasCompletedOnboarding": true, "cachedGrowthBookFeatures": set,
			"cachedGrowthBookFeaturesAt": now, "cachedFeatureFlags": set, "cachedFeatureFlagsAt": now})
		if err != nil {
			return []string{err.Error()}, ""
		}
		seeded[filepath.Join(config, ".claude.json")] = string(raw)
	}
	for path, body := range seeded {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return []string{err.Error()}, ""
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return []string{err.Error()}, ""
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), resumeWait)
	defer cancel()
	//nolint:gosec // the harness on PATH, which is what the check runs
	run := exec.CommandContext(ctx, "claude", "-p", resumeAsk, "--resume", session.ID, "--model", model,
		"--max-turns", "1", "--output-format", "json", "--add-dir", given)
	run.Dir, run.WaitDelay = home, resumeDrain
	// No way out but the stand-in: a resume asks its vendor's servers for flags too.
	run.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "CLAUDE_CONFIG_DIR=" + config,
		"CLAUDE_CODE_PROJECT_DIR_NAME=crewlet", "DISABLE_AUTOUPDATER=1", "ANTHROPIC_BASE_URL=" + server.URL,
		"ANTHROPIC_API_KEY=" + key, "HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9",
		"NO_PROXY=127.0.0.1", "LANG=C.UTF-8", "CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1"}
	said, err := run.CombinedOutput()
	for _, a := range server.Asked() {
		if !a.Request.Prompted(resumeAsk) {
			continue
		}
		read, readErr := session.HeldBy(a.Request.Body)
		if readErr != nil {
			return []string{readErr.Error()}, ""
		}
		differs = session.Differs(flags, read)
		if !bytes.Contains(a.Request.Body, []byte(resumeGiven)) {
			differs = append(differs, "its request does not hold the instructions of the directory it was handed")
		}
		return differs, read
	}
	return []string{fmt.Sprintf("it made no request (%v): %.300q", err, tail(said, 300))}, ""
}
