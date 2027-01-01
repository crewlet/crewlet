package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/machine"
)

// What the texts of emails on their way in may take of the disk.
const (
	// mostTexts is for all of them together: 300 MiB, which is twelve of the longest, as many
	// as are checked at once (internal/email/door). Who gives way where it is all taken says
	// [texts.fits].
	mostTexts = 12 * mailread.MaxMessage
	// textsOfNetwork is for those of one network: 50 MiB, which is two of the longest.
	textsOfNetwork = 2 * mailread.MaxMessage
	// staysFree is what they leave of the disk, as a backup does (docs/guides/backup.md): the
	// engine's store is on it, and a node whose disk is full commits nothing any more.
	staysFree = 1 << 30
)

// halves is how much of the disk those of one address may take, and of each block around it
// ([email.Network]), in halves of what one network may: 25 MiB, 50, 100, and 150 for all that one hoster has of
// IPv6, which is half of the whole. Why each has a bound says the door (internal/email/door). AN ADDRESS THAT IT
// KNOWS COUNTS AS A NETWORK OF ITS OWN ([email.Network.Alone]), so two of the longest from there find room.
var halves = [len(email.Network{})]int64{1, 2, 4, 6}

// ErrNoRoom is an email for which there is no place on the disk now. The error says why.
var ErrNoRoom = errors.New("mailserver: there is no room for another email at the moment")

// Keep puts the text of an email that somebody brings into a file in [Options].Folder, and counts it as from
// says. IT HAS NO NAME there, so it is gone once whoever gets it has closed it, and with the engine, whatever
// ends that.
//
// Its room is counted as it comes, so that whoever sends slowly takes no more than he has
// sent, and is free again with the file. Where there is none, or somebody else needs it more
// ([texts.fits]), the error is [ErrNoRoom], and nothing more of message is read. Any error of
// message's but [io.EOF] itself is this one's too, so a file always is a whole text. A Read that
// waits has to end with ctx.
func (s *Server) Keep(ctx context.Context, from email.Network, message io.Reader) (*os.File, error) {
	ctx, leave, err := s.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	t, err := s.texts.begin(from)
	if err == nil {
		if err = s.texts.finish(t, t.take(ctx, message)); err != nil {
			_ = t.file.Close()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("mailserver: keeping an email: %w", err)
	}
	return t.file, nil
}

// Room is whether the disk that emails lie on has room for one more of any length, [ErrNoRoom] where
// it has not. What the emails there already take of it comes back by itself, and says nothing here.
func (s *Server) Room() error {
	disk, err := s.texts.disk()
	if err == nil && disk < mailread.MaxMessage {
		err = s.texts.lacksDisk()
	}
	return err
}

// texts are the files of the emails that are on their way in, or that somebody still works on.
type texts struct {
	folder           string
	volume           func(folder string) (machine.VolumeStat, error) // [machine.StatVolume], or a test's own
	most, each, free int64                                           // [mostTexts] and the two behind it, or a test's own

	mu   sync.Mutex
	kept []*text
}

// text is one of them.
type text struct {
	in   *texts
	file *os.File
	from email.Network
	size int64 // as far as it has come
	done bool  // nothing more of it comes
	gone bool  // it gave way to somebody else's
}

// begin makes the file of a new one, where there is room for any of it.
func (all *texts) begin(from email.Network) (*text, error) {
	if err := all.room(from); err != nil {
		return nil, err
	}
	file, err := nameless(all.folder)
	if err != nil {
		return nil, fmt.Errorf("making a file without a name: %w", err)
	}
	t := &text{in: all, file: file, from: from}
	all.mu.Lock()
	defer all.mu.Unlock()
	all.kept = append(all.kept, t)
	return t, nil
}

// take takes in the whole text.
func (t *text) take(ctx context.Context, message io.Reader) error {
	piece := make([]byte, 64<<10) // as much as comes of it at once (internal/walled)
	for {
		n, end := message.Read(piece)
		if n > 0 {
			err := t.in.grow(t, int64(n))
			if err == nil {
				_, err = t.file.Write(piece[:n])
			}
			if err != nil {
				return err
			}
		}
		switch {
		case end == io.EOF: //nolint:errorlint // inside another error it is that something else ended
			return nil
		case end != nil:
			return end
		case ctx.Err() != nil:
			return context.Cause(ctx)
		}
	}
}

// finish is what the taking in of a text came to. Behind that it gives way to nobody.
func (all *texts) finish(t *text, err error) error {
	all.mu.Lock()
	defer all.mu.Unlock()
	if t.done = true; t.gone {
		return fmt.Errorf("%w: it gave way to one from where less is taken", ErrNoRoom)
	}
	return err
}

// room is nil where there is some for one more from there, or would be: nobody gives way to one
// that has not come yet.
func (all *texts) room(from email.Network) error {
	disk, err := all.disk()
	if err != nil {
		return err
	}
	all.mu.Lock()
	defer all.mu.Unlock()
	_, err = all.fits(&text{from: from}, 1, disk)
	return err
}

// disk is how much of the disk is left for texts, which is less than none where others took what has
// to stay free.
func (all *texts) disk() (int64, error) {
	if all.folder == "" {
		return 0, errors.New("Options.Folder is missing, in which emails lie on their way in")
	}
	disk, err := all.volume(all.folder)
	return disk.Available - all.free, err
}

// lacksDisk is that there is no room left on it.
func (all *texts) lacksDisk() error {
	return fmt.Errorf("%w: of the disk that %s is on %d MiB have to stay free", ErrNoRoom, all.folder, all.free>>20)
}

// grow has a text take so many bytes more, before they are written.
func (all *texts) grow(t *text, more int64) error {
	disk, err := all.disk()
	if err != nil {
		return err
	}
	all.mu.Lock()
	defer all.mu.Unlock()
	if t.gone {
		return ErrNoRoom // and nobody gives way to it
	}
	give, err := all.fits(t, more, disk)
	if err != nil {
		return err
	}
	for _, one := range give {
		one.gone = true
		_ = one.file.Close()
	}
	t.size += more
	return nil
}

// fits is which texts give way where one takes so many bytes more, on a disk that has so many
// for them all.
//
// WHERE NO ROOM IS LEFT THE ADDRESS OR BLOCK THAT TAKES THE MOST OF WHAT IT MAY GIVES WAY to one that would
// still take less: its oldest text first, and none that is there whole. Six networks could else keep
// everybody's email out, since a text has no place at the check before it is whole (internal/email/door), and
// whoever sends one slowly has half an hour for it.
func (all *texts) fits(t *text, more, disk int64) (give []*text, err error) {
	if t.size+more > mailread.MaxMessage {
		return nil, errors.New("it is longer than an email may be")
	}
	// Whoever closes a file says so to nobody else.
	all.kept = slices.DeleteFunc(all.kept, func(one *text) bool { _, closed := one.file.Stat(); return closed != nil })
	left, of := all.most, map[netip.Prefix]int64{}
	count := func(from email.Network, more int64) {
		for _, block := range from {
			if block.IsValid() {
				of[block] += more
			}
		}
	}
	for _, one := range all.kept {
		left -= one.size
		count(one.from, one.size)
	}
	count(t.from, more)
	for i, block := range t.from {
		if may := halves[i] * all.each / 2; of[block] > may {
			whose := "one address"
			if !block.IsSingleIP() {
				whose = fmt.Sprintf("one /%d", block.Bits())
			}
			return nil, fmt.Errorf("%w: those from %s may take %d MiB of the disk", ErrNoRoom, whose, may>>20)
		}
	}
	full := fmt.Errorf("%w: all of them together may take %d MiB of the disk", ErrNoRoom, all.most>>20)
	if disk < left {
		left, full = disk, all.lacksDisk()
	}
	takes := func(from email.Network) (most int64) {
		for i, block := range from {
			most = max(most, of[block]/halves[i])
		}
		return most
	}
	for left < more {
		var next *text
		most := takes(t.from)
		for _, one := range all.kept {
			if its := takes(one.from); its > most && one.size > 0 && !one.done && !slices.Contains(give, one) {
				next, most = one, its
			}
		}
		if next == nil {
			return nil, full
		}
		give, left = append(give, next), left+next.size
		count(next.from, -next.size)
	}
	return give, nil
}

// unnamed is a new file in folder whose name is taken away at once. All that an engine can leave
// there is an empty one, where it is killed between the two.
func unnamed(folder string) (*os.File, error) {
	f, err := os.CreateTemp(folder, "email-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
