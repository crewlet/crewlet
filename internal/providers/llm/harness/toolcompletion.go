package harness

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// toolCompletion turns a finished run with tools into an answer or a classified
// failure, after reporting on EVERY outcome what the run cost that nothing has
// reported yet ([recordReader.settle]). Unlike [Provider.completion]:
//
//   - A run the host ended, or its harness's turn cap ended ([llm.StopCap],
//     where [harnessprofile.Cap] can tell), is an answer of what it did.
//   - A run that never listed the host's tools had none: the harness or its
//     configuration failed, not a model that called none.
//   - The answer is the LAST response's prose where the record shows requests.
//   - NOTHING THE RUN PRINTED IS QUOTED IN AN ERROR: it carries every call's
//     arguments and tool result. A failure says stderr and the harness's failure
//     events by field ([harnessprofile.MCP.FailureEvents]).
func (p *Provider) toolCompletion(
	ctx context.Context, res *rawResult, usageDoc string, t *toolRun, connected bool,
) (*llm.Completion, error) {
	p.observeLimits(res.Stdout, p.now())
	out, read := t.reader.stdoutResult()
	if !read {
		out = extract(p.profile.Routed(), res.Stdout)
	}
	failed := res.ExitCode != 0 || out.failed
	if outcome := out.applyUsageReport(p.profile, usageDoc); outcome.unreadable() && !failed {
		log.WarnContext(ctx, "harness_usage_report_unreadable", "provider", p.key,
			"agent", p.harness, "source", usageSource(p.profile), "reason", outcome.String(),
			"input_paths", harnessprofile.PathList(p.profile.Usage.Input),
			"output_paths", harnessprofile.PathList(p.profile.Usage.Output),
			"counts_from", "the record, or an estimate")
	}

	last, model, observed := t.reader.last()
	answer := out.text
	if observed {
		answer = last
	}
	var total *llm.Usage
	if out.reported {
		u := llm.Usage{
			Input:      p.profile.Usage.PromptTokens(out.input, out.cacheRead, out.cacheWrite),
			Output:     out.output + out.reasoning,
			CacheRead:  out.cacheRead,
			CacheWrite: out.cacheWrite,
		}
		total = &u
	}
	spent := t.reader.settle(total, answer)
	completion := func(stop llm.StopReason) *llm.Completion {
		return &llm.Completion{
			Model: nonEmpty(model, p.model), Content: answer, StopReason: stop,
			InputTokens: spent.Input, OutputTokens: spent.Output,
			CacheRead: spent.CacheRead, CacheWrite: spent.CacheWrite,
		}
	}
	events := t.reader.failureDetail()
	if !connected {
		events = joinDetail("it never listed the seat's tools", events)
	}

	if hit, ok := p.spentPlan(res.spentLine); ok {
		return nil, p.classified(ctx, hit, hit.Said)
	}
	switch {
	case res.failureMarker != "":
		return nil, p.confinementFailed(res.failureMarker, res.Stderr)
	case res.timedOut:
		return nil, p.fail(llm.KindTimeout, fmt.Errorf("the model worked longer than %s without "+
			"calling a tool or answering — raise timeout_seconds if this model legitimately "+
			"reasons for longer%s", p.timeout, failureDetail(res.Stderr, events)))
	case res.stopped:
		// The host ended the run: whatever the harness's exit says is the
		// signal's doing. No stop reason — the run ending was the host's.
		return completion(""), nil
	case t.lost:
		// The run's loop was its harness's server's, and the run was aborted
		// when it went: whatever the run's own exit says is that.
		return nil, p.fail(llm.KindServer, fmt.Errorf("the %s harness's server exited %d during the run%s",
			p.harness, t.server.exitCode, failureDetail(res.Stderr, events)))
	}
	if p.box != nil && !res.Exited && res.Cause == nil && res.WaitErr != nil {
		// Its box went, and nobody ended it: the exit it has is made up.
		return nil, p.fail(llm.KindServer, fmt.Errorf("the %s harness ran, and %w%s",
			p.harness, res.WaitErr, failureDetail(res.Stderr, events)))
	}
	// A RUN THE ENGINE ENDED OVER ITS OUTPUT is refused whether or not its
	// record was read: an answer past its bound, a stream that ran as far
	// ahead of the engine's reading, a volume that would not keep the room
	// ahead. Before the cap and the markers, which would read the engine's
	// kill as the harness's own exit.
	if res.Cut != nil {
		return nil, p.fail(llm.KindServer, fmt.Errorf("the %s harness's run was cut short: %w: run "+
			"`crewlet llm doctor %s` to see what it printed%s",
			p.harness, res.Cut, p.key, failureDetail(res.Stderr, events)))
	}
	if p.capped(res, t.reader) {
		return completion(llm.StopCap), nil
	}
	if out.unasked {
		return nil, p.unaskedRun(res, out.says)
	}
	// The harness's own words where they stand: stderr, and in a run it reported
	// failed its failure events, or all it printed where that is no stream. Of a
	// stream NOTHING ELSE, though a text function's reads more ([ownWords]): it is
	// the tools' words too.
	failures, printed := "", ""
	if failed {
		failures = t.reader.failureLines()
		if p.profile.RouteOutput() != harnessprofile.OutputJSONL {
			printed = out.text
		}
	}
	if hit, ok := classifyMarkers(p.profile, harnessOutput{
		printed: printed, stdout: res.Stdout, stderr: res.Stderr, record: res.record, failed: failed,
		answered: res.answered(answer, failed), events: failures, at: p.now(), zone: p.zone,
	}); ok {
		return nil, p.classified(ctx, hit, hit.Said)
	}
	// A failure the profile names says why the run never reached its server
	// (a harness that refuses a run before it starts one); unnamed, not
	// reaching it is the news.
	if failed && out.says != "" {
		return nil, p.fail(llm.KindServer, fmt.Errorf("%s%s", failedRun(p.harness, res.ExitCode, out.says),
			failureDetail(res.Stderr, events)))
	}
	if !connected {
		return nil, p.fail(llm.KindServer, fmt.Errorf("the %s harness never reached the seat's tools: "+
			"it did not list the crewlet server's tools, so the profile's mcp block does not "+
			"match the installed harness or the relay could not start — run `crewlet llm doctor %s`%s",
			p.harness, p.key, failureDetail(res.Stderr, t.reader.failureDetail())))
	}
	if failed {
		what := failedRun(p.harness, res.ExitCode, out.says)
		return nil, p.fail(llm.KindServer, fmt.Errorf("%s%s", what, failureDetail(res.Stderr, events)))
	}
	if why := res.Unfinished(); why != "" {
		return nil, p.fail(llm.KindServer, fmt.Errorf("the %s harness exited 0, but %s%s",
			p.harness, why, failureDetail(res.Stderr, events)))
	}
	if !observed && !out.located {
		// THE PROFILE HAS DRIFTED FROM THE HARNESS — see [Provider.completion] —
		// said by the record's shape, never its lines.
		if strings.TrimSpace(res.Stdout) == "" {
			return nil, p.fail(llm.KindServer, fmt.Errorf(
				"the %s harness exited 0 but printed nothing at all%s", p.harness, stderrDetail(res.Stderr)))
		}
		return nil, p.fail(llm.KindServer, fmt.Errorf(
			"the %s harness's record showed no model request and none of the text_paths this "+
				"profile looks in resolved (%s) — the profile no longer matches the installed "+
				"harness. Run `crewlet llm doctor %s` and set providers.llm.%s.overrides.requests "+
				"or .text_paths. Its output was %s",
			p.harness, harnessprofile.PathList(p.profile.TextPaths), p.key, p.key, t.reader.shape()))
	}
	if strings.TrimSpace(answer) == "" {
		// A model outcome, the tool loop's to correct — see
		// [Provider.completion] — said here, where the counts are in hand.
		log.WarnContext(ctx, "harness_answered_nothing", "provider", p.key, "agent", p.harness,
			"model", model, "requests", t.reader.observed(), "output_tokens", spent.Output)
	}
	return completion(llm.StopEnd), nil
}

// confinementFailed is the failure of a harness that said its own confinement did
// not load — FAILED CLOSED: it was stopped before it could act without it.
func (p *Provider) confinementFailed(line, stderr string) error {
	return p.fail(llm.KindServer, fmt.Errorf("the %s harness reported that its confinement "+
		"failed to load (%q) and was stopped — the files or flags the profile gives it no "+
		"longer match the installed harness; run `crewlet llm doctor %s`%s",
		p.harness, line, p.key, failureDetail(stderr, "")))
}

// capped reports a run its harness's own turn cap ended, by the profile's
// signature: the exit status, and what it printed.
func (p *Provider) capped(res *rawResult, reader *recordReader) bool {
	c := p.profile.Cap
	if c == nil {
		return false
	}
	if c.ExitCode != nil && res.ExitCode != *c.ExitCode {
		return false
	}
	if len(c.Match) == 0 {
		return true
	}
	if p.profile.RouteOutput() == harnessprofile.OutputJSONL {
		return reader.hitCap()
	}
	doc, ok := decodeObject(strings.TrimSpace(res.Stdout))
	if !ok {
		if bare, found := outermostObject(res.Stdout); found {
			doc, ok = decodeObject(bare)
		}
	}
	return ok && matches(doc, c.Match)
}

// unaskedRun is the failure of a run that asked its model nothing
// ([harnessprofile.ErrorMatch.Unasked]): BEFORE THE MARKERS, in the profile's words
// and stderr's, never what the run printed.
func (p *Provider) unaskedRun(res *rawResult, says string) error {
	return p.fail(llm.KindServer, fmt.Errorf("%s%s", failedRun(p.harness, res.ExitCode, says), failureDetail(res.Stderr, "")))
}

// failedRun is the first sentence of a run's error the harness said failed:
// its exit, and the profile's words for the line that said so where it has
// some ([harnessprofile.ErrorMatch.Says]).
func failedRun(harness string, exit int, says string) string {
	switch {
	case says != "":
		return fmt.Sprintf("the %s harness exited %d, and %s", harness, exit, says)
	case exit != 0:
		return fmt.Sprintf("the %s harness exited %d", harness, exit)
	}
	return fmt.Sprintf("the %s harness exited 0 and reported that the run failed", harness)
}

// failureDetail is what a failed run with tools says beyond its first
// sentence: the harness's own failure events and stderr's tail, each where there
// is one.
func failureDetail(stderr, events string) string {
	var parts []string
	if strings.TrimSpace(events) != "" {
		parts = append(parts, events)
	}
	if strings.TrimSpace(stderr) != "" {
		parts = append(parts, "it wrote on stderr:\n"+tail(stderr))
	}
	if len(parts) == 0 {
		return ""
	}
	return " — " + strings.Join(parts, "; ")
}

func joinDetail(a, b string) string {
	if strings.TrimSpace(b) == "" {
		return a
	}
	return a + "; " + b
}
