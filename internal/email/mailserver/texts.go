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
	// as are checked at once (internal/email/door).
	mostTexts = 12 * mailread.MaxMessage
	// textsOfNetwork is for those of one network: 50 MiB, which is two of the longest.
	textsOfNetwork = 2 * mailread.MaxMessage
	// staysFree is what they leave of the disk, as a backup does (docs/guides/backup.md): the
	// engine's store is on it, and a node whose disk is full commits nothing any more.
	staysFree = 1 << 30
)

// ErrNoRoom is an email for which there is no place on the disk now. The error says why.
var ErrNoRoom = errors.New("mailserver: there is no room for another email at the moment")

// Keep puts the text of an email that client brings into a file in [Options].Folder. IT HAS NO
// NAME there, so it is gone once whoever gets it has closed it, and with the engine, whatever
// ends that: nobody has to look for what a crash left behind.
//
// Its room is counted as it comes, so that whoever sends slowly takes no more than he has
// sent, and is free again with the file. Where there is none the error is [ErrNoRoom], and
// nothing more of message is read. Any error of message's but [io.EOF] itself is this one's
// too, so a file always is a whole text. A Read that waits has to end with ctx.
func (s *Server) Keep(ctx context.Context, client netip.Addr, message io.Reader) (*os.File, error) {
	ctx, leave, err := s.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	t, err := s.texts.begin(email.NetworkOf(client))
	if err == nil {
		if err = t.take(ctx, message); err != nil {
			_ = t.file.Close()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("mailserver: keeping an email: %w", err)
	}
	return t.file, nil
}

// texts are the files of the emails that are on their way in, or that somebody still works on.
type texts struct {
	folder           string
	most, each, free int64 // [mostTexts] and the two behind it, or a test's own

	mu   sync.Mutex
	kept []*text
}

// text is one of them.
type text struct {
	in   *texts
	file *os.File
	from email.Network
	size int64 // as far as it has come
}

// begin makes the file of a new one, where there is room for any of it.
func (all *texts) begin(from email.Network) (*text, error) {
	if all.folder == "" {
		return nil, errors.New("Options.Folder is missing, in which emails lie on their way in")
	}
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

// room is nil where there is some for one more from a network.
func (all *texts) room(from email.Network) error {
	return all.grow(&text{from: from}, 1)
}

// grow has a text take so many bytes more, before they are written.
func (all *texts) grow(t *text, more int64) error {
	disk, err := machine.StatVolume(all.folder)
	if err != nil {
		return err
	}
	if disk.Available-more < all.free {
		return fmt.Errorf("%w: of the disk that %s is on %d MiB have to stay free", ErrNoRoom, all.folder, all.free>>20)
	}
	all.mu.Lock()
	defer all.mu.Unlock()
	// Whoever closes a file says so to nobody else.
	all.kept = slices.DeleteFunc(all.kept, func(one *text) bool { _, closed := one.file.Stat(); return closed != nil })
	parts := t.from.Parts()
	together, of := more, map[netip.Prefix]int64{}
	for _, one := range all.kept {
		together += one.size
		for part := range one.from.Parts() {
			of[part] += one.size
		}
	}
	switch {
	case t.size+more > mailread.MaxMessage:
		return errors.New("it is longer than an email may be")
	case together > all.most:
		return fmt.Errorf("%w: all of them together may take %d MiB of the disk", ErrNoRoom, all.most>>20)
	}
	for part, share := range parts {
		if of[part]+more > int64(share)*all.each {
			return fmt.Errorf("%w: those from one network may take %d MiB of the disk", ErrNoRoom, all.each>>20)
		}
	}
	t.size += more
	return nil
}

// unnamed is a new file in folder whose name is taken away at once. An engine that is killed
// between the two leaves an empty one there.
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
