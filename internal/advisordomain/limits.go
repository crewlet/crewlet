package advisordomain

import "time"

// THE BOUNDS ON WHAT IS STORED AND READ, held by the writer before a record is
// published so the log never refuses one as too large after the fact. A
// finding's body is the advisor's own words and numbers, a few kibibytes; the
// bounds below are what no detector's finding comes near.
const (
	// MaxKeyBytes bounds a finding key (class, `:`, subject key); MaxClassBytes
	// its class.
	MaxKeyBytes   = 512
	MaxClassBytes = 128

	// MaxWordBytes bounds an area, a subject kind, a hold's reason and a
	// person's handle; MaxSubjectIDBytes a subject's id.
	MaxWordBytes      = 128
	MaxSubjectIDBytes = 512

	// MaxBodyBytes bounds a finding's body: its title, why, evidence (up to
	// five cited records and their facts) and fix, as JSON.
	MaxBodyBytes = 48 << 10

	// MaxMovedBytes bounds the facts a revision or a move says moved.
	MaxMovedBytes = 8 << 10

	// MaxExplanationBytes bounds the model's words for one verdict: one to
	// three sentences.
	MaxExplanationBytes = 2 << 10

	// MaxLookReads bounds how many reads a look names, and MaxLookReadBytes each
	// of them; its cause and its advice are held to [MaxExplanationBytes] each.
	MaxLookReads     = 16
	MaxLookReadBytes = 256

	// MaxActs bounds the requests one look sends by itself, MaxActBytes what each says
	// it does and its path: a route with every name in it at its own bound.
	MaxActs     = 20
	MaxActBytes = 1 << 10

	// MaxLookFindings bounds the findings one look is begun for, and MaxLooks how
	// many looks one read answers: over a week of them at the most the duty
	// begins in a day.
	MaxLookFindings = 10
	MaxLooks        = 50

	// MaxClassesBytes bounds a run's per-class summary, a few hundred bytes a
	// class for each of the classes a run reads.
	MaxClassesBytes = 32 << 10

	// MaxModelBytes bounds a run's model pass summary.
	MaxModelBytes = 4 << 10

	// MaxReportBytes bounds a weekly report's body: its metrics, counts, top
	// five findings and summary.
	MaxReportBytes = 128 << 10

	// MaxMachinesBytes bounds the machines one record holds, as JSON, to what a
	// report's body may be: over a hundred and fifty at about 750 bytes each, and
	// several of the widest, some 30 KB.
	MaxMachinesBytes = MaxReportBytes

	// MaxPageSize is the most rows a list page answers, DefaultPageSize what a
	// page that names none takes.
	MaxPageSize     = 100
	DefaultPageSize = 50

	// MaxNonClosed bounds the duty's read of every open and applied episode:
	// a hundred times the reference company's fifty, past which the read
	// refuses rather than reconciling a slice of the list as if it were all.
	MaxNonClosed = 5000

	// MaxPending bounds the reads of runs not yet recorded, requested or left
	// by a holder that stopped: a press during a run joins it, and the next
	// holder closes what the last left, so a handful at most.
	MaxPending = 100

	// MaxAlarmEpisodes bounds one read of alarm episodes: thirty days of a
	// flapping alarm on every node of a large fleet.
	MaxAlarmEpisodes = 10_000

	// MaxEpisodes bounds one read of a key's kept episodes: ninety days of a
	// condition that returns every day.
	MaxEpisodes = 200

	// MaxMachines is the most machines one read lists the histories of: a thousand
	// nodes within thirty days, those last heard of kept.
	MaxMachines = 1000

	// MinMachinePoints and MaxMachinePoints bound the steps a machine's history is
	// answered in: a month's days, and more than a day by five minutes has (288), a
	// week by half hours (336) or a month by two hours (360).
	MinMachinePoints = 30
	MaxMachinePoints = 400

	// MaxRunRowBytes bounds one run's row as a read answers it: its class
	// summary and model pass at their bounds, and a kibibyte for its ids,
	// words and instants (each within MaxWordBytes or a timestamp).
	MaxRunRowBytes = MaxClassesBytes + MaxModelBytes + 1<<10
)

// THE RETENTION (package doc, "Retention"), swept by one expiry record a day
// ([Writer.Expire], [ExpiryFor]).
const (
	// ClosedRetention is how long a closed episode and its history are kept.
	ClosedRetention = 90 * 24 * time.Hour

	// RunRetention is how long a run is kept.
	RunRetention = 30 * 24 * time.Hour

	// ReportRetention is how long a weekly report is kept: 26 weeks.
	ReportRetention = 26 * 7 * 24 * time.Hour

	// AlarmRetention is how long a cleared alarm episode is kept.
	AlarmRetention = 30 * 24 * time.Hour

	// MachineRetention is how long what a machine did is kept.
	MachineRetention = 30 * 24 * time.Hour
)

// MachinesKept is how finely what a machine did is kept, and for how long: by the half
// hour, for as long as any of it is; by five minutes for eight days, so that any day of
// the last week can be read whole; and by the minute for two hours, so that the last
// hour can. The finer rows go a half hour's at a time.
var MachinesKept = []Kept{{Span: 30 * time.Minute}, {Span: 5 * time.Minute, Keep: 8 * 24 * time.Hour},
	{Span: time.Minute, Keep: 2 * time.Hour}}
