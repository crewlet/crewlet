package lastwhole

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// Room is what the set of a stream takes of the volume, now and from here on.
type Room struct {
	// Named is the size of all that the set names, and Taken what only the set has of that: blocks that the server dropped,
	// and copies. So much less is free.
	Named, Taken int64
	// Owed is what others may lack yet for it: the size of each block that the server has too, once that drops it, and what the
	// server's copy is still to grow by.
	Owed int64
}

// Room is that of stream's set, whose blocks the server has in live. leads is how much the stream's leader holds, as far as
// anybody knows.
//
// THE SERVER'S COPY GROWS TO WHAT IT HELD AT THE LOOK, OR TO WHAT THE LEADER HOLDS where that is more: a stream that grew while
// this member was away is sent whole, and faster than the next look comes.
func (s *Sets) Room(stream, live string, leads int64) (Room, error) {
	named, taken, err := Beside(s.Blocks(stream), live)
	if err != nil {
		return Room{}, err
	}
	has, err := sizesIn(live)
	if err != nil {
		return Room{}, err
	}
	return Room{Named: named, Taken: taken, Owed: named - taken + max(max(named, leads)-total(has), 0)}, nil
}

// Beside is the size of the blocks in dir, named, and of those that none of others has too, by the very file.
func Beside(dir string, others ...string) (named, taken int64, err error) {
	kept, err := sizesIn(dir)
	if err != nil {
		return 0, 0, err
	}
	for name, held := range kept {
		named += held.Size()
		shared := false
		for _, other := range others {
			is, unread := os.Stat(filepath.Join(other, name))
			if unread != nil && !errors.Is(unread, fs.ErrNotExist) {
				return 0, 0, unread
			}
			shared = shared || unread == nil && os.SameFile(is, held)
		}
		if !shared {
			taken += held.Size()
		}
	}
	return named, taken, nil
}

// Extra is blocks that somebody keeps beside the sets, and that go before any of those.
type Extra struct {
	// Taken is the size of what nobody else has of them, and Owed of what the server has too.
	Taken, Owed int64
	// Go removes them.
	Go func() error
}

// ToName is [Sets.Room] once the set names all that live has, as after a renewal ([Sets.Renew]).
func (s *Sets) ToName(stream, live string, leads int64) (Room, error) {
	is, err := s.Room(stream, live, leads)
	if err != nil {
		return Room{}, err
	}
	has, err := sizesIn(live)
	is.Named = max(is.Named, total(has))
	is.Owed = max(is.Owed, total(has)+max(leads-total(has), 0))
	return is, err
}

func total(sizes map[string]os.FileInfo) (all int64) {
	for _, is := range sizes {
		all += is.Size()
	}
	return all
}

// NoRoom is whether err is of a volume that is full, or a quota on it.
func NoRoom(err error) bool { return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) }

// Way is what [Sets.GiveWay] goes by.
type Way struct {
	// Free is what the volume has free, Used what is taken of it, and Leave how much others need free there.
	Free, Used, Leave int64
	// Live is where the server has the blocks of a stream.
	Live func(stream string) string
	// Renews is the streams whose set is about to be renewed, or made, and as what.
	Renews map[string]Copy
	// Leads is how much the leader of each stream holds that is known.
	Leads map[string]int64
	// First is what goes before any set, the first of it first.
	First []Extra
}

// Given is what went for want of room.
type Given struct {
	Streams []string
	// Bytes is how much room they gave.
	Bytes int64
	// First is how many of [Way.First] went before.
	First int
	// Short is whether others still lack room, with nothing left to give.
	Short bool
}

// GiveWay gives whole sets up, the one that names most first, until the volume has free what others need and what the rest
// may take yet. One that is about to be made goes before it is, and before any of them [Way.First].
func (s *Sets) GiveWay(w Way) (Given, error) {
	owed := int64(0)
	for _, extra := range w.First {
		owed += extra.Owed
	}
	grows := owed
	for _, leads := range w.Leads {
		grows += leads
	}
	if w.Free >= w.Leave+w.Used+grows {
		return Given{}, nil // More than that no set can be owed, so no file has to be looked at.
	}
	type set struct {
		stream string
		Room
	}
	var sets []set
	var errs []error
	for stream := range s.of {
		room, err := s.Room(stream, w.Live(stream), w.Leads[stream])
		if _, renews := w.Renews[stream]; renews && err == nil {
			room, err = s.ToName(stream, w.Live(stream), w.Leads[stream])
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("lastwhole: read what the kept names of stream %s take: %w", stream, err))
			continue
		}
		sets, owed = append(sets, set{stream, room}), owed+room.Owed
	}
	for stream := range w.Renews {
		if _, kept := s.of[stream]; kept {
			continue
		}
		room, err := s.ToName(stream, w.Live(stream), w.Leads[stream])
		if err != nil {
			errs = append(errs, fmt.Errorf("lastwhole: read what names for the blocks of stream %s would take: %w", stream, err))
			continue
		}
		sets, owed = append(sets, set{stream, room}), owed+room.Owed
	}
	slices.SortFunc(sets, func(a, b set) int { return cmp.Or(cmp.Compare(b.Named, a.Named), cmp.Compare(a.stream, b.stream)) })
	var out Given
	free := w.Free
	for _, extra := range w.First {
		if free >= w.Leave+owed {
			break
		}
		if err := extra.Go(); err != nil {
			errs = append(errs, err)
			continue
		}
		out.First, free, owed = out.First+1, free+extra.Taken, owed-extra.Owed
	}
	for _, is := range sets {
		if free+out.Bytes >= w.Leave+owed {
			return out, errors.Join(errs...)
		}
		if is.Named == 0 {
			break
		}
		if err := s.GiveUp(is.stream, w.Renews[is.stream]); err != nil {
			errs = append(errs, err)
			continue
		}
		out.Streams, out.Bytes, owed = append(out.Streams, is.stream), out.Bytes+is.Taken, owed-is.Owed
	}
	out.Short = free+out.Bytes < w.Leave
	return out, errors.Join(errs...)
}
