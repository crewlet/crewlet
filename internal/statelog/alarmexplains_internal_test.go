package statelog

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// WHAT AN ALARM SAYS OF THE FAULTS BESIDE IT. While a state of the machine or of what the
// fleet shares stands on a node, any error there is put down to it, and none elsewhere; an
// alarm made of a line has that line put down to it wherever it is logged, and no other. A
// model's or a tool server's alarm explains nothing: it is no finding, so an error put down
// to it would be nobody's to find. Work stands still under three of them until a person
// ends it.
//
// Mutations: drop or add a flag on any row; explain another node's lines by the
// environment's, or only its own by a line's.
func TestWhatAnAlarmSaysOfTheFaultsBesideIt(t *testing.T) {
	t.Parallel()
	environment := []Kind{KindApplyLag, KindClockSkew, KindFeedStopped, KindFloorUnknown, KindLogStopped,
		KindLogTruncated, KindMaintenanceOpen, KindPoolStarved, KindStreamCopyShort,
		KindStreamWritesStopped, KindVolumeLow, KindWALLarge}
	halting := []Kind{KindExecutorResumeBlocked, KindLogStopped, KindLogTruncated, KindStreamWritesStopped}
	lines := map[string]Kind{
		"artifacts_serve_content_damaged": KindObjectsMissing,
		"code_compaction_invalid":         KindCodeCompactionBehind,
		"code_compaction_rejected":        KindCodeCompactionBehind,
		"code_pack_checksum_mismatch":     KindCodeCopyDamaged,
		"harness_memory_unread":           KindHarnessMemoryHeldUp,
		"sandbox_resume_failed":           KindExecutorResumeBlocked,
	}
	if got := slices.Sorted(slices.Values(EnvironmentKinds())); !slices.Equal(got, environment) {
		t.Errorf("the environment's alarms are %q, want %q", got, environment)
	}
	for _, kind := range Kinds() {
		if got, want := Halts(kind), slices.Contains(halting, kind); got != want {
			t.Errorf("%s halts work %t, want %t", kind, got, want)
		}
		of := slices.Contains(environment, kind)
		if Explains(kind, "any_other_line", true) != of || Explains(kind, "any_other_line", false) {
			t.Errorf("%s explains a line of its own node or of another's, want its own %t", kind, of)
		}
		for line, made := range lines {
			if got := Explains(kind, line, false); got != (kind == made) {
				t.Errorf("%s explains %s wherever it is logged %t, want %t", kind, line, got, kind == made)
			}
		}
	}
	page := AlarmReference()
	for _, r := range table {
		if r.each != nil && (r.environment || r.halts || len(r.explains) > 0) {
			t.Errorf("%s is about one entry and speaks for the faults beside it, where no finding of it is raised", r.kind)
		}
		for _, line := range r.explains {
			if !regexp.MustCompile("(?m)^- `" + string(r.kind) + "`: .*`" + line + "`").MatchString(page) {
				t.Errorf("the reference does not say %s is put down to %s", line, r.kind)
			}
		}
	}
}

// EVERY LINE AN ALARM IS MADE OF IS ONE THE ENGINE LOGS AT ERROR. One that is renamed is no
// longer put down to its alarm, so one fault would be found twice, once as Crewlet's own.
//
// Mutation: misspell one in the table.
func TestEveryLineAnAlarmIsMadeOfIsLogged(t *testing.T) {
	t.Parallel()
	missing := map[string]*regexp.Regexp{}
	for _, r := range table {
		for _, line := range r.explains {
			missing[line] = regexp.MustCompile(`\.Error(Context)?\([^"]*"` + regexp.QuoteMeta(line) + `"`)
		}
	}
	if len(missing) == 0 {
		t.Fatal("no alarm is made of a line: there is nothing to look for")
	}
	root := sourcetree.Root(t)
	for _, dir := range []string{"internal", "cmd"} {
		err := sourcetree.Walk(filepath.Join(root, dir), func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return err
			}
			src, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			maps.DeleteFunc(missing, func(line string, logs *regexp.Regexp) bool {
				return bytes.Contains(src, []byte(strconv.Quote(line))) && logs.Match(src)
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	for _, line := range slices.Sorted(maps.Keys(missing)) {
		t.Errorf("%s is said to make an alarm and no line at error is named that", line)
	}
}
