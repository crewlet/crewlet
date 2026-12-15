package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

func lines(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(prefix)
		b.WriteString(strings.Repeat("-", 40))
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString("\n")
	}
	return b.String()
}

// A report or failure within the record's bound is carried as itself.
func TestARunsAccountWithinTheRecordIsCarriedAsItself(t *testing.T) {
	t.Parallel()
	short := Result{Text: "Outcome: succeeded", Error: "a warning"}
	if got := fitResult(short); got.Text != short.Text || got.Error != short.Error {
		t.Errorf("an account within the bound changed: %+v", got)
	}
}

// AN ACCOUNT PAST THE RECORD IS NEVER CUT: it keeps WHOLE lines up to the
// bound and says how many it left out: the report its opening, the failure
// BOTH ENDS (its end names what broke; its start holds the engine's exit status
// and harness error).
//
// Mutation: keep a failure's end alone, and the exit status is gone.
func TestAnAccountPastTheRecordDropsWholeLinesAndSaysSo(t *testing.T) {
	t.Parallel()
	report := "Outcome: succeeded\n" + lines("report", 8000)
	const status = "the harness exited with status 1:\n"
	failure := status + lines("noise", 8000) + "FATAL: migrations/0007.sql is missing"
	got := fitResult(Result{Text: report, Error: failure})

	head, note, ok := strings.Cut(got.Text, "\n(")
	if !ok || !strings.Contains(note, "later line(s)") {
		t.Fatalf("the report's left-out lines are not announced: …%q", got.Text[max(0, len(got.Text)-200):])
	}
	if !strings.HasSuffix(head, "\n") || !strings.HasPrefix(report, head) || !strings.HasPrefix(head, "Outcome: succeeded\n") {
		t.Error("the report did not keep whole lines from its opening")
	}
	if len(head) > MaxRunTextBytes {
		t.Errorf("the report kept %d bytes, past the bound", len(head))
	}

	start, rest, ok := strings.Cut(got.Error, "(")
	note, tail, ok2 := strings.Cut(rest, ")\n")
	if !ok || !ok2 || !strings.Contains(note, "intervening line(s)") {
		t.Fatalf("the failure's left-out lines are not announced: %.200q", got.Error)
	}
	if !strings.HasPrefix(start, status) || !strings.HasPrefix(failure, start) || !strings.HasSuffix(start, "\n") {
		t.Errorf("the failure did not keep whole lines from its start, the exit status first: %.120q", start)
	}
	if len(start) > MaxRunTextBytes/failureHeadShare {
		t.Errorf("the failure's start kept %d bytes, past its share", len(start))
	}
	if !strings.HasSuffix(failure, "\n"+tail) || !strings.HasSuffix(tail, "FATAL: migrations/0007.sql is missing") {
		t.Error("the failure did not keep whole lines from its end")
	}
	if len(start)+len(tail) > MaxRunTextBytes {
		t.Errorf("the failure kept %d bytes, past the bound", len(start)+len(tail))
	}
}

// THE COORDINATOR'S OWN PREFIX FITS THE ROOM A RUNNER LEAVES IT: a runner's
// MaxFailureBytes failure with the wall-clock-cap sentence ([endedAtDeadline])
// in front is still carried whole by the record, so what the runner chose to
// keep of its harness's error is what a reader sees; the sentence leaves most
// of the reserve for what redaction adds where the pieces join.
//
// Mutation: set failureReserve to zero, and the failure loses lines.
func TestTheCoordinatorsPrefixFitsTheRoomARunnerLeavesIt(t *testing.T) {
	t.Parallel()
	deadline := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	prefix := len(endedAtDeadline(Result{Error: "x"}, deadline, "").Error) - len("x")
	if prefix > failureReserve/2 {
		t.Errorf("the deadline's sentence takes %d of the %d-byte reserve; want at most half", prefix, failureReserve)
	}
	failure := lines("stderr", MaxFailureBytes/48)
	failure += strings.Repeat("e", MaxFailureBytes-len(failure))
	ended := endedAtDeadline(Result{Error: failure}, deadline, "")
	got := fitText(ended)
	if got.Success || got.Error != ended.Error || !strings.HasSuffix(got.Error, failure) {
		t.Fatalf("the ended run reads success %v and a %d-byte failure; want it failed, the sentence "+
			"and the runner's failure whole, %d bytes", got.Success, len(got.Error), len(ended.Error))
	}
}

// A single line past the whole budget leaves nothing to keep, and the note
// says so rather than showing a fragment of it.
func TestALineLongerThanTheRecordIsLeftOutWhole(t *testing.T) {
	t.Parallel()
	line := strings.Repeat("x", MaxRunTextBytes+1)
	got := wholeLines(PartReport, line, MaxRunTextBytes)
	if strings.Contains(got, "x") || !strings.Contains(got, "1 later line(s)") {
		t.Errorf("an over-long line was cut rather than left out: %.120q", got)
	}
}

// EVERY BACKEND REFUSES A FILE PAST THE CAP, since a clipped report reads as a
// finished one. The rule runs at a 1 KiB cap, where the +1 and the refusal
// naming its cap take the branches they take at 32 MiB, then on the local
// backend at the REAL cap, through a box its constructor built, over a sparse
// file that costs the disk nothing.
func TestAFilePastTheCapIsRefusedNotClipped(t *testing.T) {
	t.Parallel()
	const small = 1 << 10
	exact, err := readCapped(io.LimitReader(zeros{}, small), "findings", small)
	if err != nil || len(exact) != small {
		t.Fatalf("a file of exactly the cap: %d bytes, %v", len(exact), err)
	}
	_, err = readCapped(io.LimitReader(zeros{}, small+1), "findings", small)
	var tooLarge *FileTooLargeError
	if !errors.Is(err, ErrFileTooLarge) || !errors.As(err, &tooLarge) ||
		tooLarge.Limit != small || tooLarge.Path != "findings" || !strings.Contains(err.Error(), "past 1 KiB") {
		t.Fatalf("a file past the cap: %v, want ErrFileTooLarge naming findings and its 1 KiB", err)
	}

	dir := t.TempDir()
	if got, err := readHomeFile(boxLayout{id: "b", root: dir}, "absent", "absent", MaxFileBytes); got != nil || err != nil {
		t.Errorf("a missing file = %q, %v; want empty, the poll's contract", got, err)
	}
	local, err := NewLocal(LocalOptions{Placement: Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), Spec{Placement: Direct})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = box.Close(context.WithoutCancel(t.Context())) })
	big := box.Home() + "/stderr"
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := box.ReadFile(t.Context(), big); !errors.As(err, &tooLarge) || tooLarge.Limit != MaxFileBytes {
		t.Errorf("a local file past the real cap: %v, want ErrFileTooLarge at MaxFileBytes", err)
	}
}

// EVERY BOX READS WHOLE UP TO MAXFILEBYTES unless a suite said otherwise: the
// fake, a direct box from Create, and a reattached box of either placement
// (Create's container branch needs a runtime, and gives no cap like the rest).
// The contract suite certifies the fake and local boxes at a cap of its own,
// so this ties that cap to the engine's.
func TestEveryBoxReadsWholeUpToMaxFileBytes(t *testing.T) {
	t.Parallel()
	if MaxFileBytes != 32<<20 {
		t.Errorf("MaxFileBytes = %d, want the 32 MiB its doc argues for", MaxFileBytes)
	}
	if got := NewFakeSandbox("box").ReadCap(); got != MaxFileBytes {
		t.Errorf("a fake box reads %d bytes whole, want MaxFileBytes", got)
	}
	direct, err := NewLocal(LocalOptions{Placement: Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	created, err := direct.Create(t.Context(), Spec{Placement: Direct})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = created.Close(context.WithoutCancel(t.Context())) })
	reattached, err := direct.reattach(created.ID())
	if err != nil {
		t.Fatalf("reattach: %v", err)
	}
	container := &Local{opts: LocalOptions{Placement: Container, StateDir: t.TempDir()}}
	layout, err := container.layout("contract")
	if err != nil {
		t.Fatalf("layout: %v", err)
	}
	if err := os.MkdirAll(layout.root, 0o700); err != nil {
		t.Fatal(err)
	}
	reattachedContainer, err := container.reattach("contract")
	if err != nil {
		t.Fatalf("reattach a container box: %v", err)
	}
	for name, box := range map[string]Sandbox{
		"a created direct box": created, "a reattached direct box": reattached,
		"a reattached container box": reattachedContainer,
	} {
		if got := ReadLimit(box); got != MaxFileBytes {
			t.Errorf("%s reads %d bytes whole, want MaxFileBytes", name, got)
		}
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// A GAP'S SENTENCE IS BOUNDED AND REDACTED, AND ONLY A GAP HAS ONE: a runner
// writes it in its own words from what the box left, which a person reads on
// the launch record, so it is cut to MaxSpendGapWhyBytes and held to the
// redactor like every word of the result; a result with no gap carries none.
//
// Mutation: drop the bound, the redaction, or the clearing, and a check goes red.
func TestAGapsSentenceIsBoundedAndRedacted(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("c", 36)
	got := boundBox(Result{SpendGap: types.SpendCut,
		SpendGapWhy: "the line holding " + secret + " was past the bound " + strings.Repeat("x", 2*MaxSpendGapWhyBytes)})
	if len(got.SpendGapWhy) > MaxSpendGapWhyBytes || strings.Contains(got.SpendGapWhy, secret) ||
		!strings.HasPrefix(got.SpendGapWhy, "the line holding ") {
		t.Errorf("the gap's sentence is %d bytes, %q; want its opening within %d, the token redacted",
			len(got.SpendGapWhy), got.SpendGapWhy[:min(len(got.SpendGapWhy), 80)], MaxSpendGapWhyBytes)
	}
	if got := boundBox(Result{SpendGapWhy: "a sentence with no gap"}); got.SpendGapWhy != "" {
		t.Errorf("a result with no gap carries the sentence %q", got.SpendGapWhy)
	}
}
