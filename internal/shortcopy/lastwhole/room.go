package lastwhole

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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

// sizes is what the blocks of a set and the server's own of its stream took when they were read last. A LOOK COMES EVERY FEW
// SECONDS, and reading 10,000 files took 0.2 s of cpu, so in between it goes by these. Where the server dropped a block or was
// sent one since, they ask for too much, and for too little by what it wrote to the last block that is named, 8 MiB at most.
type sizes struct {
	named, taken, has int64
}

// Read reads the sizes of stream's set and of the server's own blocks in live again, by which the looks go from here on.
func (s *Sets) Read(stream, live string) error {
	delete(s.sizes, stream)
	named, taken, err := Beside(s.Blocks(stream), live)
	has, unread := sizesIn(live)
	if err = errors.Join(err, unread); err != nil {
		return fmt.Errorf("lastwhole: read what the kept names of stream %s take: %w", stream, err)
	}
	s.sizes[stream] = sizes{named: named, taken: taken, has: total(has)}
	return nil
}

// Taken is what only stream's set has, as it was read last.
func (s *Sets) Taken(stream string) int64 { return s.sizes[stream].taken }

// room is a set's, by these and by how much the stream's leader holds, as far as anybody knows.
//
// THE SERVER'S COPY GROWS TO WHAT IT HELD AT THE LOOK, OR TO WHAT THE LEADER HOLDS where that is more: a stream that grew while
// this member was away is sent whole, and faster than the next look comes.
func (is sizes) room(leads int64) Room {
	return Room{Named: is.named, Taken: is.taken, Owed: is.named - is.taken + max(max(is.named, leads)-is.has, 0)}
}

// renewed is that of a set once it names all that the server has, as after a renewal ([Sets.Renew]).
func (is sizes) renewed(leads int64) Room {
	out := is.room(leads)
	out.Named, out.Owed = max(out.Named, is.has), max(out.Owed, is.has+max(leads-is.has, 0))
	return out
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

func total(files map[string]os.FileInfo) (all int64) {
	for _, is := range files {
		all += is.Size()
	}
	return all
}

// NoRoom is whether err is of a volume that is full, or a quota on it.
func NoRoom(err error) bool { return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) }

// Way is what [Sets.GiveWay] goes by.
type Way struct {
	// Free is what the volume has free, and Leave how much others need free there.
	Free, Leave int64
	// Live is where the server has the blocks of a stream.
	Live func(stream string) string
	// Renews is the streams whose set is about to be renewed, or made, and as what.
	Renews map[string]Copy
	// Leads is how much the leader of each stream holds that is known.
	Leads map[string]int64
	// First is what goes before any set, the first of it first, read as it is now, and Owes what all of that was owed when it
	// was read last.
	First func() ([]Extra, error)
	Owes  int64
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

// set is a stream's, made or about to be, and what room it takes once it is.
type set struct {
	stream string
	Room
}

// all is the sets there are and those that w is about to make, and what they are owed, by the sizes that were read last. Those
// of a set that is renewed, which names more from now on, are read first, and so are ones that nobody read yet and, where again
// is set, all the others: read has the streams it was done for.
func (s *Sets) all(w Way, again bool, read map[string]bool) (sets []set, owed int64, errs []error) {
	streams := slices.Collect(maps.Keys(s.of))
	for stream := range w.Renews {
		if _, kept := s.of[stream]; !kept {
			streams = append(streams, stream)
		}
	}
	for _, stream := range streams {
		_, renews := w.Renews[stream]
		if _, known := s.sizes[stream]; !read[stream] && (again || renews || !known) {
			if err := s.Read(stream, w.Live(stream)); err != nil {
				errs = append(errs, err)
				continue
			}
			read[stream] = true
		}
		room := s.sizes[stream].room(w.Leads[stream])
		if renews {
			room = s.sizes[stream].renewed(w.Leads[stream])
		}
		sets, owed = append(sets, set{stream, room}), owed+room.Owed
	}
	return sets, owed, errs
}

// GiveWay gives whole sets up, the one that names most first, until the volume has free what others need and what the rest
// may take yet. One that is about to be made goes before it is, and before any of them [Way.First].
//
// BY THE SIZES THAT WERE READ LAST THERE IS ROOM, or nothing is left to give, or all are read again: nothing goes for a size that
// is no longer so.
func (s *Sets) GiveWay(w Way) (Given, error) {
	read := map[string]bool{}
	sets, owed, errs := s.all(w, false, read)
	if len(errs) == 0 && w.Free >= w.Leave+w.Owes+owed {
		return Given{}, nil
	}
	var first []Extra
	var unread error
	if w.First != nil {
		first, unread = w.First()
	}
	if len(first) > 0 || slices.ContainsFunc(sets, func(is set) bool { return is.Named > 0 }) {
		sets, owed, errs = s.all(w, true, read)
	}
	errs = append(errs, unread)
	for _, extra := range first {
		owed += extra.Owed
	}
	slices.SortFunc(sets, func(a, b set) int { return cmp.Or(cmp.Compare(b.Named, a.Named), cmp.Compare(a.stream, b.stream)) })
	var out Given
	free := w.Free
	for _, extra := range first {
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
