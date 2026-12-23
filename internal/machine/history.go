package machine

import (
	"math"
	"slices"
	"time"
)

// Step is what a machine did for one step of its history, from At on.
type Step struct {
	At  time.Time
	Did Summary
}

// History is the steps of a machine's history as columns, one to a figure and each as
// long as At: a chart draws a column, and a figure costs a step a few bytes.
//
// A FIGURE HAS ITS NAME AND UNIT IN A [Reading], but for two. A size is in the MiB it is
// kept in: its bytes would be twice as long, say no more, and take a model's read of a
// history past what one step holds. And what there was of a thing (Cores, Room,
// SwapTotal) is the least any of a step's readings found, whose room is what the node
// could have of it: what it used and what was left.
//
// A figure no reading of a step had is null there, and one no step had is absent.
type History struct {
	At []time.Time `json:"at"`
	// Readings is how many readings each step is of.
	Readings []int64 `json:"readings"`

	CPU      CPUHistory      `json:"cpu,omitzero"`
	Memory   MemoryHistory   `json:"memory,omitzero"`
	Network  NetworkHistory  `json:"network,omitzero"`
	Pressure PressureHistory `json:"pressure,omitzero"`
	Crewlet  CrewletHistory  `json:"crewlet,omitzero"`
	Volumes  []VolumeHistory `json:"volumes,omitempty"`
}

// Line is one figure over the steps: what a step's readings had on average, and the
// highest of them.
type Line struct {
	Average []*float64 `json:"average"`
	Highest []*float64 `json:"highest"`
}

// CPUHistory is [CPU] over the steps, LoadAverage that of one minute alone.
type CPUHistory struct {
	Cores       []*float64 `json:"cores,omitempty"`
	Used        Line       `json:"used,omitzero"`
	IOWait      Line       `json:"iowait,omitzero"`
	Steal       Line       `json:"steal,omitzero"`
	LoadAverage Line       `json:"load_average,omitzero"`
}

// MemoryHistory is [Memory] over the steps.
type MemoryHistory struct {
	Room      []*float64 `json:"room_mib,omitempty"`
	Used      Line       `json:"used_mib,omitzero"`
	SwapTotal []*float64 `json:"swap_total_mib,omitempty"`
	SwapUsed  Line       `json:"swap_used_mib,omitzero"`
}

// VolumeHistory is a [Volume] over the steps, with everything it held in any of them.
type VolumeHistory struct {
	Mount   string     `json:"mount"`
	Holds   []Holding  `json:"holds"`
	Room    []*float64 `json:"room_mib,omitempty"`
	Used    Line       `json:"used_mib,omitzero"`
	Read    Line       `json:"read_bytes_per_second,omitzero"`
	Written Line       `json:"written_bytes_per_second,omitzero"`
}

// NetworkHistory is [Network] over the steps.
type NetworkHistory struct {
	In  Line `json:"in_bytes_per_second,omitzero"`
	Out Line `json:"out_bytes_per_second,omitzero"`
}

// PressureHistory is [Pressure] over the steps.
type PressureHistory struct {
	CPU    Line `json:"cpu,omitzero"`
	Memory Line `json:"memory,omitzero"`
	IO     Line `json:"io,omitzero"`
}

// CrewletHistory is [Crewlet] over the steps, without the boxes by name.
type CrewletHistory struct {
	Engine ShareHistory    `json:"engine,omitzero"`
	Runs   TogetherHistory `json:"runs,omitzero"`
	Checks TogetherHistory `json:"checks,omitzero"`
}

// ShareHistory is [Share] over the steps.
type ShareHistory struct {
	Cores  Line `json:"cores,omitzero"`
	Memory Line `json:"memory_mib,omitzero"`
}

// TogetherHistory is [Together] over the steps.
type TogetherHistory struct {
	Count Line `json:"count,omitzero"`
	ShareHistory
}

// HistoryOf is steps as columns.
func HistoryOf(steps []Step) History {
	c := columns(steps)
	h := History{
		At: make([]time.Time, len(steps)), Readings: make([]int64, len(steps)),
		CPU: CPUHistory{
			Cores:       c.least(inThousandths, func(s Summary) int64 { return s.Cores }),
			Used:        c.line(inThousandths, func(s Summary) Figure { return s.CPU }),
			IOWait:      c.line(inThousandths, func(s Summary) Figure { return s.IOWait }),
			Steal:       c.line(inThousandths, func(s Summary) Figure { return s.Steal }),
			LoadAverage: c.line(inThousandths, func(s Summary) Figure { return s.Load }),
		},
		Memory: MemoryHistory{
			Room:      c.least(whole, func(s Summary) int64 { return s.MemoryRoom }),
			Used:      c.line(whole, func(s Summary) Figure { return s.Memory }),
			SwapTotal: c.least(whole, func(s Summary) int64 { return s.SwapRoom }),
			SwapUsed:  c.line(whole, func(s Summary) Figure { return s.Swap }),
		},
		Network: NetworkHistory{
			In:  c.line(whole, func(s Summary) Figure { return s.In }),
			Out: c.line(whole, func(s Summary) Figure { return s.Out }),
		},
		Pressure: PressureHistory{
			CPU:    c.line(inThousandths, func(s Summary) Figure { return s.CPUWaited }),
			Memory: c.line(inThousandths, func(s Summary) Figure { return s.MemoryWaited }),
			IO:     c.line(inThousandths, func(s Summary) Figure { return s.IOWaited }),
		},
		Crewlet: CrewletHistory{
			Engine: c.share(func(s Summary) ShareSummary { return s.Engine }),
			Runs:   c.together(func(s Summary) TogetherSummary { return s.Runs }),
			Checks: c.together(func(s Summary) TogetherSummary { return s.Checks }),
		},
	}
	var mounts []string
	for i, s := range steps {
		h.At[i], h.Readings[i] = s.At, s.Did.Readings
		for _, v := range s.Did.Volumes {
			mounts = append(mounts, v.Mount)
		}
	}
	slices.Sort(mounts)
	for _, mount := range slices.Compact(mounts) {
		h.Volumes = append(h.Volumes, c.volume(mount))
	}
	return h
}

// columns are the steps a history's columns are read off.
type columns []Step

// line is the figure of finds in each step, said in unit.
func (c columns) line(unit func(float64) float64, of func(Summary) Figure) Line {
	l := Line{Average: make([]*float64, len(c)), Highest: make([]*float64, len(c))}
	had := false
	for i, s := range c {
		if f := of(s.Did); f[0] > 0 {
			had = true
			l.Average[i], l.Highest[i] = new(unit(float64(f[1])/float64(f[0]))), new(unit(float64(f[2])))
		}
	}
	if !had {
		return Line{}
	}
	return l
}

// least is what there was of the thing of finds in each step, said in unit.
func (c columns) least(unit func(float64) float64, of func(Summary) int64) []*float64 {
	out := make([]*float64, len(c))
	had := false
	for i, s := range c {
		if v := of(s.Did); v > 0 {
			had = true
			out[i] = new(unit(float64(v)))
		}
	}
	if !had {
		return nil
	}
	return out
}

func (c columns) share(of func(Summary) ShareSummary) ShareHistory {
	return ShareHistory{
		Cores:  c.line(inThousandths, func(s Summary) Figure { return of(s).Cores }),
		Memory: c.line(whole, func(s Summary) Figure { return of(s).Memory }),
	}
}

func (c columns) together(of func(Summary) TogetherSummary) TogetherHistory {
	return TogetherHistory{
		Count:        c.line(ofRuns, func(s Summary) Figure { return of(s).Count }),
		ShareHistory: c.share(func(s Summary) ShareSummary { return of(s).ShareSummary }),
	}
}

func (c columns) volume(mount string) VolumeHistory {
	of := func(s Summary) VolumeSummary {
		if i := slices.IndexFunc(s.Volumes, func(v VolumeSummary) bool { return v.Mount == mount }); i >= 0 {
			return s.Volumes[i]
		}
		return VolumeSummary{}
	}
	out := VolumeHistory{
		Mount:   mount,
		Room:    c.least(whole, func(s Summary) int64 { return of(s).Room }),
		Used:    c.line(whole, func(s Summary) Figure { return of(s).Used }),
		Read:    c.line(whole, func(s Summary) Figure { return of(s).Read }),
		Written: c.line(whole, func(s Summary) Figure { return of(s).Written }),
	}
	for _, s := range c {
		out.Holds = bothHold(out.Holds, of(s.Did).Holds)
	}
	return out
}

// The units a summary's whole numbers are said in, none finer than it is kept: a longer
// fraction is only bytes to whoever reads it.
func inThousandths(v float64) float64 { return math.Round(v) / 1000 }
func whole(v float64) float64         { return math.Round(v) }

// ofRuns is a count, whose average is a fraction.
func ofRuns(v float64) float64 { return math.Round(v*1000) / 1000 }
