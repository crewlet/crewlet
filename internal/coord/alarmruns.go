package coord

import (
	"cmp"
	"slices"
	"time"
)

// AlarmRuns is the alarms about the company's models and tool servers, as one node's
// alarm table judges them. Every data node judges each of them alike, so a node says here
// what it finds of the company, by the name of what is wrong, and on its presence what
// stands on the node itself ([NodeStatus.Alarms]).
type AlarmRuns struct {
	// Runs is each of them, in [CompareAlarmRuns]' order; a record holds the first
	// [MaxAlarmRuns].
	Runs []AlarmRun `json:"runs,omitempty"`
	// More is how many more stand than it names.
	More int `json:"more,omitempty"`
}

// AlarmRun is one alarm about one model or tool server: one that stands, or one that had
// settled and cleared less than statelog.RelapseWindow ago, so that a raise would be the
// same run.
type AlarmRun struct {
	// Kind is the alarm's name as the published table spells it ([AlarmMark.Kind]).
	Kind string `json:"kind"`
	// Entry is what it is about: the model entry's key, or the MCP server's name.
	Entry string `json:"entry"`
	// Since is its run's first raise, on the clock of the node that says so, to the
	// second.
	//fleettime:local it says when to a person; that the run stays is Settled, that node's word
	Since time.Time `json:"since,omitzero"`
	// Stands is whether it is up, and Settled whether it stays ([AlarmMark.Settled]).
	Stands  bool `json:"stands,omitempty"`
	Settled bool `json:"settled,omitempty"`
}

// CompareAlarmRuns orders runs as a reader wants them: the ones that stand first, of those
// the longest-standing first, then by kind and entry.
func CompareAlarmRuns(a, b AlarmRun) int {
	if a.Stands != b.Stands {
		if a.Stands {
			return -1
		}
		return 1
	}
	return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Entry, b.Entry))
}

// CompanyAlarmRuns is the alarms about the company's models and tool servers as the fleet
// has them: what this node's own table says of them, own, and every other live node's
// record. Nil where nobody has judged them, which is never none.
//
// ONE THAT SEVERAL NODES SAY IS ONE RUN, up and settled where any of them says so, and
// since the earliest of them: each data node raises it on its own, a moment apart, and
// whichever is asked must name one instant.
func CompanyAlarmRuns(self string, own *AlarmRuns, records map[string]NodeStatusRecord) *AlarmRuns {
	said := []*AlarmRuns{own}
	for node, r := range records {
		// THIS NODE'S TABLE, NEVER ITS RECORD, which is as old as its last write.
		if node != self {
			said = append(said, r.Alarms)
		}
	}
	type which struct{ kind, entry string }
	var out *AlarmRuns
	at, most := map[which]int{}, 0
	for _, a := range said {
		if a == nil {
			continue
		}
		if out == nil {
			out = &AlarmRuns{}
		}
		most = max(most, standing(a.Runs)+a.More)
		for _, r := range a.Runs {
			i, seen := at[which{r.Kind, r.Entry}]
			if !seen {
				at[which{r.Kind, r.Entry}] = len(out.Runs)
				out.Runs = append(out.Runs, r)
				continue
			}
			was := &out.Runs[i]
			was.Stands, was.Settled = was.Stands || r.Stands, was.Settled || r.Settled
			if r.Since.Before(was.Since) {
				was.Since = r.Since
			}
		}
	}
	if out != nil {
		out.More = max(0, most-standing(out.Runs))
		slices.SortFunc(out.Runs, CompareAlarmRuns)
	}
	return out
}

// standing is how many of runs are up.
func standing(runs []AlarmRun) int {
	n := 0
	for _, r := range runs {
		if r.Stands {
			n++
		}
	}
	return n
}

// Bounds on a node's alarm row. MaxAlarmRuns at once is one cause that every server and
// model met, and the first of them say so as well as all. MaxAlarmNameBytes is past every
// name a build writes: a model entry's key is at most 63 characters, an MCP server's name
// 32, and an alarm's 28. At their widest they store 14,220 bytes.
const (
	MaxAlarmRuns      = 64
	MaxAlarmNameBytes = 64
)

// fitAlarmRuns is a within its row's bounds, counting what stands and is left out.
func fitAlarmRuns(a AlarmRuns) AlarmRuns {
	kept := min(len(a.Runs), MaxAlarmRuns)
	a.Runs, a.More = slices.Clone(a.Runs[:kept]), a.More+standing(a.Runs[kept:])
	for i := range a.Runs {
		r := &a.Runs[i]
		r.Kind, r.Entry = fitBytes(r.Kind, MaxAlarmNameBytes), fitBytes(r.Entry, MaxAlarmNameBytes)
	}
	return a
}

// alarmRunsOf reads a node's alarm row, nil where it holds none this build can read. A run
// that names no alarm, nothing it is about or no instant, which no build writes, is dropped.
func alarmRunsOf(row []byte) *AlarmRuns {
	a := partOf[AlarmRuns](row, "alarms")
	if a != nil {
		a.Runs = slices.DeleteFunc(a.Runs, func(r AlarmRun) bool {
			return r.Kind == "" || r.Entry == "" || r.Since.IsZero()
		})
	}
	return a
}
