package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// brokerCopies is the embedded broker's short copies, declared here by its caller
// and satisfied by the JetStream queue ([jetstream.Queue.ShortCopies]).
type brokerCopies interface {
	ShortCopies() []shortcopy.Short
	CopiesSetAside() []shortcopy.SetAside
	UncomparedCopies() []shortcopy.Uncompared
	LastWholeCopies() shortcopy.Kept
	LeaveFree(bytes func() (int64, error))
	RefillShortCopies(ctx context.Context)
}

// startCopyRefills lets this node's embedded broker take a short copy anew. Past the
// publish gate alone: a refill writes a stream's configuration, as a capacity
// operation does, and a node that publishes runs only while none is open
// ([Engine.admit]).
func (e *Engine) startCopyRefills(ctx context.Context) {
	if b, ok := e.backends.Queue.(brokerCopies); ok {
		b.RefillShortCopies(ctx)
	}
}

// shortCopiesReading fills the alarm reading with the streams this node's
// embedded broker holds fewer messages of than another member
// (`stream_copy_short`).
func (e *Engine) shortCopiesReading(now time.Time, out *statelog.Reading) {
	if e.backends == nil {
		return
	}
	if b, ok := e.backends.Queue.(brokerCopies); ok {
		shortCopies(b.ShortCopies(), now, out)
	}
}

// brokerCopiesReport is what the retention report says of this node's embedded broker's copies beside its
// alarm: the old blocks it keeps, the copies nobody could compare, and the blocks of the last whole ones.
func (e *Engine) brokerCopiesReport() (says statelog.BrokerCopies) {
	if e.backends == nil {
		return says
	}
	b, ok := e.backends.Queue.(brokerCopies)
	if !ok {
		return says
	}
	until := func(goes time.Time) *time.Time {
		if goes = goes.UTC(); goes.IsZero() {
			return nil
		}
		return &goes
	}
	for _, s := range b.CopiesSetAside() {
		says.SetAside = append(says.SetAside, statelog.SetAsideReport{Stream: s.Stream, Dir: s.Dir, KeptUntil: until(s.Goes)})
	}
	for _, u := range b.UncomparedCopies() {
		says.Uncompared = append(says.Uncompared, statelog.UncomparedReport{Stream: u.Stream, Beside: u.Beside, Since: u.Since.UTC(), Why: u.Why})
	}
	if of := b.LastWholeCopies(); of.Streams > 0 || of.GivenUp > 0 {
		says.LastWhole = &statelog.LastWholeReport{Streams: of.Streams, Bytes: of.Bytes, Dirs: of.Dirs, KeptUntil: until(of.Goes), GivenUp: of.GivenUp}
	}
	return says
}

// limitLastWholeCopies has what the embedded broker keeps of whole copies give way before anything else of this node
// lacks room for it.
func (e *Engine) limitLastWholeCopies() {
	if b, ok := e.backends.Queue.(brokerCopies); ok && e.boot != nil {
		b.LeaveFree(e.brokerVolumeNeeds)
	}
}

// brokerVolumeNeeds is how much of the volume under stream.store_dir has to be free for the others that write there:
// what `volume_low` ends at or a new box wants, and where this node's scheduled backups go there too, the next one. BY
// THE FIGURES THOSE GO BY, and by what the last one was refused for, so none of them ever lacks what is
// kept of whole copies.
func (e *Engine) brokerVolumeNeeds() (int64, error) {
	dir := e.boot.Stream.StoreDir
	if schedule := e.ownBackups.Load(); schedule != nil {
		stands := schedule.Status()
		if machine.SameVolume(dir, stands.Dir) {
			wants, err := e.backups.Wants(stands.Dir)
			if stands.Owed == backupschedule.SkipNoRoom {
				wants = max(wants, stands.Needs)
			}
			return wants, err
		}
	}
	room, err := e.backups.Room(dir)
	return room.Leaves, err
}

// shortCopies fills out with short at now, naming the stream that lacks the most, or
// before any that takes writes the one that lacks the most of those that take none.
func shortCopies(short []shortcopy.Short, now time.Time, out *statelog.Reading) {
	out.ShortCopies = len(short)
	for i, s := range short {
		halted, first := s.Halt != "", out.ShortCopyHalt != ""
		// One that only the files tell of lacks 0 by its counts.
		if i > 0 && (first && !halted || first == halted && s.Missing <= out.ShortCopyMissing) {
			continue
		}
		out.ShortCopyStream, out.ShortCopyMember, out.ShortCopyMissing = s.Stream, s.Member, s.Missing
		out.ShortCopyWhole, out.ShortCopyAlike = s.Whole, s.Alike
		out.ShortCopyRefill, out.ShortCopyHalt = s.Refill, s.Halt
		out.ShortCopyFor = max(now.Sub(s.Since), 0)
	}
}
