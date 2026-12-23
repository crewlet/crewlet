package executor

import (
	"cmp"
	"slices"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// RESIDENT PEAK. On a `direct` or unbounded `container` cell a run's harness
// lives in the node's memory beside the engine, so each runner declares the
// most its harness's process tree held ([Harness.ResidentPeak]) on the release
// its profile is written for: headless against a stand-in model API, summed
// VmRSS sampled every 20 ms, once as a one-turn run (the larger of a 31-byte
// and a 400 KB brief) and once resuming a session padded to 16, 64, 128 and
// 256 MiB of transcript in many lines, each point its runs' largest. The
// growth is no one slope (Kimi Code's flattens, Muse Code's steepens), so the
// figure is the curve. docs/concepts/code-sandbox.md, "Each runner's
// memory", lists them.

// ResidentPeak is one harness's declared peak memory as a function of the
// session its run resumes.
type ResidentPeak struct {
	// Release is the harness release the points were measured on.
	Release string

	// Points are the measured peaks, ascending by Session, the first at
	// Session zero (a run that resumes nothing).
	Points []PeakPoint

	// ResumesUpTo is the largest session the harness resumes, below the
	// largest a take keeps, zero where it resumed every session measured up
	// to that bound. A launch carrying a larger one fails, holding what the
	// curve says at its size before it does.
	ResumesUpTo int64
}

// PeakPoint is one measurement: the run's peak resident bytes, resuming a
// session of Session bytes of plaintext.
type PeakPoint struct {
	Session  int64
	Resident int64
}

// Base is the peak of a run that resumes nothing.
func (p ResidentPeak) Base() int64 { return p.Points[0].Resident }

// At is the peak of a run resuming a session of session bytes: the upper
// envelope of the points (each the largest at or below its session, since a
// larger session never holds less), interpolated linearly between them. Every
// declared curve reaches [executorkeep.SessionPlainMaxBytes], the largest
// session a take keeps, so no carried session is past its last point; one
// that were is held at the last segment's slope.
func (p ResidentPeak) At(session int64) int64 {
	env := p.envelope()
	i, _ := slices.BinarySearchFunc(env, session, func(e PeakPoint, s int64) int {
		return cmp.Compare(e.Session, s)
	})
	switch {
	case i < len(env) && env[i].Session == session:
		return env[i].Resident
	case i == 0:
		return env[0].Resident
	case i == len(env):
		i--
	}
	a, b := env[i-1], env[i]
	return a.Resident + (b.Resident-a.Resident)*(session-a.Session)/(b.Session-a.Session)
}

// Most is the peak of a run resuming the largest session a take keeps.
func (p ResidentPeak) Most() int64 { return p.At(executorkeep.SessionPlainMaxBytes) }

// MostResumed is the peak of a run resuming the largest session its harness
// resumes ([ResidentPeak.ResumeBound]).
func (p ResidentPeak) MostResumed() int64 { return p.At(p.ResumeBound()) }

// ResumeBound is the largest session the harness resumes:
// [ResidentPeak.ResumesUpTo], or the largest a take keeps.
func (p ResidentPeak) ResumeBound() int64 {
	if p.ResumesUpTo > 0 {
		return min(p.ResumesUpTo, executorkeep.SessionPlainMaxBytes)
	}
	return executorkeep.SessionPlainMaxBytes
}

// Resuming is the peak of a run resuming a session of plain bytes, as its
// take counted it, held to the largest the harness resumes; zero plain, a
// session nobody counted, is weighed at that largest.
func (p ResidentPeak) Resuming(plain int64) int64 {
	if plain <= 0 {
		return p.MostResumed()
	}
	return p.At(min(plain, p.ResumeBound()))
}

// LargestWithin is the largest session a run resuming it holds within budget
// bytes, as [ResidentPeak.At] weighs it, held to the largest the harness
// resumes; zero where not even a run resuming nothing fits.
func (p ResidentPeak) LargestWithin(budget int64) int64 {
	env := p.envelope()
	if env[0].Resident > budget {
		return 0
	}
	for i := 1; i < len(env); i++ {
		a, b := env[i-1], env[i]
		if b.Resident <= budget {
			continue
		}
		// THE LARGEST x THAT At's OWN ROUNDING KEEPS WITHIN: At rounds down,
		// so on a segment rising less than a byte a byte several sessions
		// weigh the same, and the largest of them is the answer.
		rise, run := b.Resident-a.Resident, b.Session-a.Session
		within := a.Session + ((budget-a.Resident+1)*run-1)/rise
		return min(within, p.ResumeBound())
	}
	return p.ResumeBound()
}

func (p ResidentPeak) envelope() []PeakPoint {
	env := slices.Clone(p.Points)
	for i := 1; i < len(env); i++ {
		env[i].Resident = max(env[i].Resident, env[i-1].Resident)
	}
	return env
}

// measuredPeak is a harness's curve from its measurements in MiB: the
// one-turn peak, then the resume peaks at 16, 64, 128 and 256 MiB.
func measuredPeak(release string, base, at16, at64, at128, at256 int64) ResidentPeak {
	return ResidentPeak{Release: release, Points: []PeakPoint{
		{0, base << 20}, {16 << 20, at16 << 20}, {64 << 20, at64 << 20},
		{128 << 20, at128 << 20}, {executorkeep.SessionPlainMaxBytes, at256 << 20}}}
}

// ResidentPeak is this runner's harness's declared peak memory
// ([Harness.ResidentPeak]).
func (r *Runner) ResidentPeak() ResidentPeak { return r.harness.ResidentPeak() }

// ResidentPeakOn is what a run of the harness named name holds of its node's
// memory in a box in cell: the harness's declared curve, each point with what
// the cell holds for a job beside it ([sandbox.JobMemory]). What a node sizes
// its boxes' line by and judges a launch's need by; false for a name no runner
// has.
func ResidentPeakOn(name string, cell sandbox.Placement) (ResidentPeak, bool) {
	peak, ok := ResidentPeakOf(name)
	if !ok {
		return ResidentPeak{}, false
	}
	peak.Points = slices.Clone(peak.Points)
	for i := range peak.Points {
		peak.Points[i].Resident += sandbox.JobMemory(cell)
	}
	return peak, true
}

// ResidentPeakOf is the declared peak of the runner whose harness is named
// name; false for a name no runner has.
func ResidentPeakOf(name string) (ResidentPeak, bool) {
	h := harnessNamed(name)
	if h == nil {
		return ResidentPeak{}, false
	}
	return New(h).ResidentPeak(), true
}
