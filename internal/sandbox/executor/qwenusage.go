package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/boxhome"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// QwenUsageRecord is Qwen Code's own usage file: one line a process, written
// as it exits cleanly or on SIGTERM, never on a kill -9, naming per model the
// requests it made and their tokens, its managed memory's recall selector
// among them, which the session's records have no line for (measured on 0.28.4).
// A CONTINUED SESSION'S LINE MAY COUNT ITS EARLIER RUNS TOO: 0.28.4's resume
// replays the chat file's requests, answered and failed, into the same counters
// (measured, 7 runs of 7), so the run's own are what is past those. A line that
// says it is `runScoped`, as 0.31.0's does (measured), counts the run's alone.
func (p Paths) QwenUsageRecord() string { return p.QwenDir() + "/usage_record.jsonl" }

// QwenUsageBefore is the usage file's size in bytes as the run began
// ([qwenUsageBefore]): a box that keeps its home between turns (#2508's kept
// homes) holds earlier runs' lines in the same file, which the run's charge
// never reads.
func (p Paths) QwenUsageBefore() string { return p.WorkDir() + "/qwen-usage-before" }

// qwenUsageMaxBytes bounds the run's part of the usage file. A line is one
// process's counters, per model and per tool (about 1 KiB measured with three
// tools; every tool Qwen Code offers keeps it under 8 KiB), and a run is one
// process, its relaunch's child writing the one line (measured on 0.28.4).
// 64 KiB holds eight such lines with room to spare; past it the run's
// reading is refused, never cut short, since a total read in part is no total.
const qwenUsageMaxBytes = 64 << 10

// qwenUsageMaxLines bounds the lines read past the launch: a run writes one,
// so more than a handful is a file the model's shell wrote, not a total.
const qwenUsageMaxLines = 16

// qwenUsageBefore records [Paths.QwenUsageBefore] before the harness starts:
// the file's size, 0 where there is none, `refused` where it is a link or not
// a regular file, which the run's reading refuses ([QwenCode.usageTotal]).
func qwenUsageBefore(paths Paths) string {
	q := shellword.Quote
	return `uf=` + q(paths.QwenUsageRecord()) + `; if [ -L "$uf" ] || { [ -e "$uf" ] && [ ! -f "$uf" ]; }; then ` +
		`echo refused; elif [ -f "$uf" ]; then wc -c < "$uf" | tr -d ' '; else echo 0; fi > ` + q(paths.QwenUsageBefore())
}

// usageTotal is what a harness's own total of the run's usage says: its spend
// and requests, or why it could not be read whole (why is "" where it was).
// unwritten is a total the harness never wrote, as a kill -9 leaves it, rather
// than one that does not read: its run is marked so ([markTotal]). own is one
// that says it counts the run alone, past which nothing is taken off. failed is
// how many of the requests it says were refused or lost.
type usageTotal struct {
	spend            runSpend
	requests, failed int
	why              string
	unwritten, own   bool
}

// qwenUsageUnwritten is the total of a run that wrote no usage line.
var qwenUsageUnwritten = usageTotal{why: "the harness wrote no usage line (it did not exit cleanly)", unwritten: true}

// usageTotalled is a harness that keeps a total of each run's usage beside
// the record its requests are counted off, which counts some calls that
// record has no line for ([chargedTotal]). earlier is what that record says the
// session's earlier runs made, nil where it does not read.
type usageTotalled interface {
	usageTotal(ctx context.Context, box sandbox.Sandbox, paths Paths, earlier *recordSpend) (usageTotal, error)
}

// usageTotal implements [usageTotalled]: the usage file's lines past its size
// at the launch, read as hostile input. THE HOME MAY OUTLIVE THE TURN, so the
// launch's size is what keeps an earlier run's lines out, never a fresh home; and
// ANOTHER BOX'S MAY LEAD TO THE SAME ~/.qwen, whose lines are told by the
// directory each names ([recordHomes]).
// A file the box refuses ([refusedRecord]) or that is not there is a total
// unread, the run charged its record; only a box that did not answer is an error.
// The total is the run's own: as the lines say, or past the session's earlier
// runs' ([usageTotal.past]).
func (QwenCode) usageTotal(ctx context.Context, box sandbox.Sandbox, paths Paths, earlier *recordSpend) (
	usageTotal, error) {
	raw, err := box.ReadFile(ctx, paths.QwenUsageBefore())
	if reason := refusedRecord(err); reason != "" {
		return usageTotal{why: fmt.Sprintf("the usage file's size at the launch could not be read (%s)", reason)}, nil
	}
	if err != nil {
		return usageTotal{}, fmt.Errorf("executor: reading Qwen Code's usage file size at the launch: %w", err)
	}
	before, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || before < 0 {
		return usageTotal{why: "the usage file's size at the launch was not recorded, or it was not a file"}, nil
	}
	rc, size, err := box.OpenRange(ctx, paths.QwenUsageRecord(), before, qwenUsageMaxBytes+1)
	if reason := refusedRecord(err); reason != "" {
		return usageTotal{why: fmt.Sprintf("the usage file could not be read (%s)", reason)}, nil
	}
	if err != nil {
		return usageTotal{}, fmt.Errorf("executor: opening Qwen Code's usage file: %w", err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		return usageTotal{}, fmt.Errorf("executor: reading Qwen Code's usage file: %w", err)
	}
	switch {
	case size < before:
		return usageTotal{why: "the usage file shrank since the launch"}, nil
	case size == before:
		return qwenUsageUnwritten, nil
	case len(body) > qwenUsageMaxBytes:
		return usageTotal{why: fmt.Sprintf("the run's usage lines pass %d bytes", qwenUsageMaxBytes)}, nil
	}
	homes, err := recordHomesOf(ctx, box, paths, paths.QwenDir())
	if err != nil {
		return usageTotal{}, err
	}
	total := qwenUsageLines(body, homes)
	if total.why != "" || total.own {
		return total, nil
	}
	if earlier == nil {
		fresh, err := qwenSessionFresh(ctx, box, paths)
		if err != nil {
			return usageTotal{}, err
		}
		if !fresh {
			return usageTotal{why: "the usage line may count the session's earlier runs, whose record was not read"}, nil
		}
		earlier = &recordSpend{}
	}
	return total.past(*earlier), nil
}

// qwenSessionFresh reports whether the run began its own session, off the
// launch's record of the lines its chat file held ([Paths.QwenRunStart]): none.
// That is the record's first line; each past it is a note a hook kept
// ([qwenRunFrom]). A record the box refuses, or that does not read, vouches
// for nothing.
func qwenSessionFresh(ctx context.Context, box sandbox.Sandbox, paths Paths) (bool, error) {
	raw, err := box.ReadFile(ctx, paths.QwenRunStart())
	if refusedRecord(err) != "" {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("executor: reading where Qwen Code's run began in its session: %w", err)
	}
	start, _, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n")
	_, lines, _ := strings.Cut(start, " ")
	return lineCount(lines) == 0, nil
}

// past is what t counts beyond earlier, the requests the harness replayed into
// its counters from the session's record as it resumed it. The record is the
// figure to take off, not the earlier run's own total, which also holds the
// calls the record has no line for and the resume never replayed. Earlier
// requests that do not all read, or a total below theirs, leave no total.
func (t usageTotal) past(earlier recordSpend) usageTotal {
	if earlier.uncharged > 0 || earlier.unread > 0 {
		return usageTotal{why: "the usage line counts the session's earlier runs, whose requests do not all read"}
	}
	t.requests -= earlier.requests + earlier.failed
	t.failed = max(0, t.failed-earlier.failed)
	t.spend.input -= earlier.spend.input
	t.spend.cacheRead -= earlier.spend.cacheRead
	t.spend.output -= earlier.spend.output
	if min(t.requests, t.spend.input, t.spend.cacheRead, t.spend.output) < 0 {
		return usageTotal{why: "the usage line shows less than the session's earlier runs recorded"}
	}
	return t
}

// answered is t with the requests that were refused or lost taken off, which are
// no steps of the run's: as many as the line says (0.31.0's `errors`), or, of one
// that does not say (0.28.4's), as many as the run's record shows.
func (t usageTotal) answered(record *recordSpend) usageTotal {
	failed := t.failed
	if failed == 0 && record != nil {
		failed = record.failed
	}
	t.requests -= failed
	return t
}

// qwenUsageLines totals the usage lines of body that are the run's, by homes,
// its own alone where every one of them says it is. A line that does not read or
// that nothing shows to be the run's or another box's, a line the file has not
// ended, or more of the run's than a run writes leave no total: a total missing a
// process's counters is no total.
func qwenUsageLines(body []byte, homes recordHomes) usageTotal {
	if !bytes.HasSuffix(body, []byte("\n")) {
		return usageTotal{why: "the usage file ends inside a line"}
	}
	total := usageTotal{own: true}
	ran := 0
	for line := range bytes.SplitSeq(bytes.TrimSuffix(body, []byte("\n")), []byte("\n")) {
		var rec struct {
			Project   string `json:"project"` // the directory its process worked in
			RunScoped bool   `json:"runScoped"`
			Models    map[string]struct {
				Requests     json.Number `json:"requests"`
				Errors       json.Number `json:"errors"`
				InputTokens  json.Number `json:"inputTokens"`
				OutputTokens json.Number `json:"outputTokens"`
				CachedTokens json.Number `json:"cachedTokens"`
			} `json:"models"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Models == nil {
			return usageTotal{why: "a usage line does not read"}
		}
		switch homes.of(rec.Project) {
		case boxhome.Another:
			continue
		case boxhome.Unsaid:
			return usageTotal{why: "a usage line in a directory shared with other homes names none of them"}
		case boxhome.Own:
		}
		if ran++; ran > qwenUsageMaxLines {
			return usageTotal{why: fmt.Sprintf("the run's part of the usage file holds more than %d lines", qwenUsageMaxLines)}
		}
		total.own = total.own && rec.RunScoped
		for _, m := range rec.Models {
			req, okR := usageCount(m.Requests)
			failed, okF := 0, true
			if m.Errors != "" {
				failed, okF = usageCount(m.Errors)
			}
			in, okI := usageCount(m.InputTokens)
			out, okO := usageCount(m.OutputTokens)
			cached, okC := usageCount(m.CachedTokens)
			if !okR || !okF || !okI || !okO || !okC || cached > in || failed > req {
				return usageTotal{why: "a usage line's counters do not read"}
			}
			// INPUT HOLDS THE CACHE, OUTPUT THE THOUGHTS, as each chat line
			// states them ([qwenEvents.countRequest]).
			total.requests += req
			total.failed += failed
			total.spend.input += in - cached
			total.spend.cacheRead += cached
			total.spend.output += out
		}
	}
	if ran == 0 {
		return qwenUsageUnwritten
	}
	return total
}

// usageCount reads a counter: a whole number from zero to MaxInt32 (a run's
// tokens are far below it), else not a counter.
func usageCount(n json.Number) (int, bool) {
	v, err := strconv.ParseInt(string(n), 10, 32)
	return int(v), err == nil && v >= 0
}

// chargedTotal is a run's charge once its harness's own total is read
// ([usageTotalled]): where the total reads and shows at least the requests
// answered, every one the stream or the record holds, each figure is the larger of the two, so a total
// the model's shell rewrote never charges less than the record showed;
// otherwise the record's charge stands, a lower bound that may leave out
// what only the total counts (Qwen Code's recall), and the why names the
// shape the total did not read whole in ([totalUnread] marks the run). THE
// TOTAL RAISES NO STEP COUNT: it does not tell a step from a side call.
func chargedTotal(spent *runSpend, answered int, total usageTotal) (*runSpend, string) {
	if total.why == "" && total.requests < answered {
		total.why = fmt.Sprintf("the usage file shows %d requests answered, fewer than the %d counted", total.requests, answered)
	}
	if total.why != "" {
		return spent, total.why
	}
	var charged runSpend
	if spent != nil {
		charged = *spent
	}
	charged.input = max(charged.input, total.spend.input)
	charged.cacheRead = max(charged.cacheRead, total.spend.cacheRead)
	charged.output = max(charged.output, total.spend.output)
	return &charged, ""
}

// markTotal is a run's charge and gap once its harness's own total is read
// ([chargedTotal]): a run charged off its record alone, the total unread, is
// marked by [totalUnread] unless an earlier read already marked it, whose
// reason stands. A total read whole clears no gap: it may be a line the
// model's shell wrote, so it raises a figure and never vouches for one.
func markTotal(spent *runSpend, answered int, total usageTotal, gap types.SpendGap, why types.SpendGapWhy) (
	*runSpend, types.SpendGap, types.SpendGapWhy) {
	spent, unread := chargedTotal(spent, answered, total)
	if unread != "" && !gap.Gapped() {
		gap, why = totalUnread(spent, total)
	}
	return spent, gap, why
}

// totalUnread is the gap of a run charged off its record alone, its harness's
// own total unread: cut, or unknown where the record charged nothing. Two
// reasons: a total never written says the run did not exit cleanly; one that
// does not read, that what only the total counts may be left out.
func totalUnread(spent *runSpend, total usageTotal) (types.SpendGap, types.SpendGapWhy) {
	why := types.SpendWhyUsageTotalUnread
	if total.unwritten {
		why = types.SpendWhyUsageLineMissing
	}
	if spent == nil {
		return types.SpendUnknown, why
	}
	return shortBy(*spent, why)
}
