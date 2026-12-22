package machine

import (
	"cmp"
	"math"
	"slices"
)

// Summary is what a machine did over a stretch of time, out of the readings taken in
// it ([Summarize]): how each figure stood, not when. Two of one machine add up
// ([Summary.Add]), so a longer stretch's is made of its shorter ones'.
//
// WHOLE NUMBERS, since it is kept in a replicated row, which every data node writes
// to the same bytes: a processor, a share and the load average in thousandths, as
// fine as a reading has them; memory and disks in MiB; traffic in bytes a second. A
// figure no reading had is absent, never zero.
//
// WHAT THERE WAS OF A THING is the least of it any reading found, so that a machine
// whose memory others took shows it shrink.
type Summary struct {
	// Readings is how many it is of.
	Readings int64 `json:"readings"`

	// Cores is how many processors there were, and CPU how many were busy.
	Cores  int64  `json:"cores,omitempty"`
	CPU    Figure `json:"cpu,omitzero"`
	IOWait Figure `json:"iowait,omitzero"`
	Steal  Figure `json:"steal,omitzero"`
	// Load is the load average of a reading's last minute.
	Load Figure `json:"load,omitzero"`

	// MemoryRoom is what the node could have had, what it used among it, and SwapRoom
	// the swap of a machine that has any.
	MemoryRoom int64  `json:"memory_room,omitempty"`
	Memory     Figure `json:"memory,omitzero"`
	SwapRoom   int64  `json:"swap_room,omitempty"`
	Swap       Figure `json:"swap,omitzero"`

	// In and Out are what crossed the network.
	In  Figure `json:"in,omitzero"`
	Out Figure `json:"out,omitzero"`

	// CPUWaited, MemoryWaited and IOWaited are the share of the time some work stood
	// waiting for each ([Pressure]).
	CPUWaited    Figure `json:"cpu_waited,omitzero"`
	MemoryWaited Figure `json:"memory_waited,omitzero"`
	IOWaited     Figure `json:"io_waited,omitzero"`

	// Engine, Runs and Checks are what Crewlet itself used ([Crewlet]).
	Engine ShareSummary    `json:"engine,omitzero"`
	Runs   TogetherSummary `json:"runs,omitzero"`
	Checks TogetherSummary `json:"checks,omitzero"`

	// Volumes is each volume, in the order of their mounts: at most
	// [MaxSummaryVolumes], a further one left out.
	Volumes []VolumeSummary `json:"volumes,omitempty"`
}

// ShareSummary is how much of the machine something used ([Share]).
type ShareSummary struct {
	Cores  Figure `json:"cores,omitzero"`
	Memory Figure `json:"memory,omitzero"`
}

// TogetherSummary is what several boxes used, and how many there were ([Together]).
type TogetherSummary struct {
	Count Figure `json:"count,omitzero"`
	ShareSummary
}

// VolumeSummary is one volume: what it held of the node's, sorted, how much there was
// for the node to use, what was used, and what its disk moved.
type VolumeSummary struct {
	Mount   string    `json:"mount"`
	Holds   []Holding `json:"holds"`
	Room    int64     `json:"room,omitempty"`
	Used    Figure    `json:"used,omitzero"`
	Read    Figure    `json:"read,omitzero"`
	Written Figure    `json:"written,omitzero"`
}

// MaxSummaryVolumes is twice the volumes one reading can have, one for each of
// [Holdings]: past them all, though a node's directories move while it is measured.
const MaxSummaryVolumes = 16

// Figure is one figure over several readings: how many of them had it, their sum, and
// the highest. Its zero is one that none had.
type Figure [3]int64

// Summarize is r as the summary of one reading.
func Summarize(r Reading) Summary {
	s := Summary{Readings: 1}
	if c := r.CPU; c != nil {
		s.Cores = thousandths(c.Cores)
		s.CPU, s.IOWait, s.Steal = ofPart(c.Used), ofPart(c.IOWait), ofPart(c.Steal)
		if c.LoadAverage != nil {
			s.Load = ofPart(&c.LoadAverage[0])
		}
	}
	if m := r.Memory; m != nil {
		s.MemoryRoom, s.Memory = mebibytes(m.Used+m.Available), figureOf(mebibytes(m.Used))
		if m.SwapTotal != nil && *m.SwapTotal > 0 {
			s.SwapRoom, s.Swap = mebibytes(*m.SwapTotal), ofBytes(m.SwapUsed)
		}
	}
	if n := r.Network; n != nil {
		s.In, s.Out = figureOf(n.In), figureOf(n.Out)
	}
	if p := r.Pressure; p != nil {
		s.CPUWaited, s.MemoryWaited, s.IOWaited = ofPart(p.CPU), ofPart(p.Memory), ofPart(p.IO)
	}
	if c := r.Crewlet; c != nil {
		s.Engine, s.Runs, s.Checks = ofShare(c.Engine), ofTogether(c.Runs), ofTogether(c.Checks)
	}
	for _, v := range r.Volumes {
		one := VolumeSummary{Mount: v.Mount, Holds: slices.Sorted(slices.Values(v.Holds)),
			Room: mebibytes(v.Used + v.Free), Used: figureOf(mebibytes(v.Used))}
		if v.Read != nil {
			one.Read = figureOf(*v.Read)
		}
		if v.Written != nil {
			one.Written = figureOf(*v.Written)
		}
		s.Volumes = withVolume(s.Volumes, one)
	}
	return s
}

// Add is s and o as one summary, of the readings of both.
func (s Summary) Add(o Summary) Summary {
	s.Readings += o.Readings
	s.Cores, s.MemoryRoom, s.SwapRoom = leastOf(s.Cores, o.Cores), leastOf(s.MemoryRoom, o.MemoryRoom),
		leastOf(s.SwapRoom, o.SwapRoom)
	for _, f := range []struct {
		to *Figure
		by Figure
	}{
		{&s.CPU, o.CPU}, {&s.IOWait, o.IOWait}, {&s.Steal, o.Steal}, {&s.Load, o.Load},
		{&s.Memory, o.Memory}, {&s.Swap, o.Swap}, {&s.In, o.In}, {&s.Out, o.Out},
		{&s.CPUWaited, o.CPUWaited}, {&s.MemoryWaited, o.MemoryWaited}, {&s.IOWaited, o.IOWaited},
	} {
		*f.to = f.to.plus(f.by)
	}
	s.Engine, s.Runs, s.Checks = s.Engine.plus(o.Engine), s.Runs.plus(o.Runs), s.Checks.plus(o.Checks)
	s.Volumes = slices.Clone(s.Volumes)
	for _, v := range o.Volumes {
		s.Volumes = withVolume(s.Volumes, v)
	}
	return s
}

// withVolume is volumes with v's readings: added to those of its mount, or v in its
// place, unless there are as many as a summary has. It may write into volumes.
func withVolume(volumes []VolumeSummary, v VolumeSummary) []VolumeSummary {
	at, seen := slices.BinarySearchFunc(volumes, v.Mount, func(have VolumeSummary, mount string) int {
		return cmp.Compare(have.Mount, mount)
	})
	switch {
	case seen:
		have := volumes[at]
		volumes[at] = VolumeSummary{Mount: v.Mount, Holds: bothHold(have.Holds, v.Holds),
			Room: leastOf(have.Room, v.Room), Used: have.Used.plus(v.Used), Read: have.Read.plus(v.Read),
			Written: have.Written.plus(v.Written)}
	case len(volumes) < MaxSummaryVolumes:
		volumes = slices.Insert(volumes, at, v)
	}
	return volumes
}

// bothHold is what either holds, sorted and each once.
func bothHold(a, b []Holding) []Holding {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

func (s ShareSummary) plus(o ShareSummary) ShareSummary {
	return ShareSummary{Cores: s.Cores.plus(o.Cores), Memory: s.Memory.plus(o.Memory)}
}

func (t TogetherSummary) plus(o TogetherSummary) TogetherSummary {
	return TogetherSummary{Count: t.Count.plus(o.Count), ShareSummary: t.ShareSummary.plus(o.ShareSummary)}
}

func (f Figure) plus(o Figure) Figure { return Figure{f[0] + o[0], f[1] + o[1], max(f[2], o[2])} }

// leastOf is the lesser of a and b, zero being one not told.
func leastOf(a, b int64) int64 {
	if a == 0 || b == 0 {
		return a + b
	}
	return min(a, b)
}

// figureOf is a figure as one reading had it.
func figureOf(v int64) Figure { return Figure{1, v, v} }

// ofPart is a processor's or a share's figure, and ofBytes a size's: none where the
// reading had none.
func ofPart(v *float64) Figure {
	if v == nil {
		return Figure{}
	}
	return figureOf(thousandths(*v))
}

func ofBytes(v *int64) Figure {
	if v == nil {
		return Figure{}
	}
	return figureOf(mebibytes(*v))
}

func ofShare(s Share) ShareSummary {
	return ShareSummary{Cores: ofPart(s.Cores), Memory: ofBytes(s.Memory)}
}

func ofTogether(t *Together) TogetherSummary {
	if t == nil {
		return TogetherSummary{}
	}
	return TogetherSummary{Count: figureOf(int64(t.Count)), ShareSummary: ofShare(t.Share)}
}

// thousandths and mebibytes are v in the units a summary keeps, to the nearest.
func thousandths(v float64) int64 { return int64(math.Round(v * 1000)) }
func mebibytes(v int64) int64     { return (v + 1<<19) >> 20 }
