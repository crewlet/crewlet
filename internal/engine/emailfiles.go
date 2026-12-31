package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

// THE BOOK OF ALL EMAILS ON ANY NODE, and how much room its files have. The rows are asked
// through the estate router, which answers from this node's own copy while that serves, and the
// files are sealed and opened here, so a node without company data reads an email like any
// other. How much room there is, only the node that decides has to know.

const (
	// emailShare is which part of the file store the files of emails may take: the fifth
	// part. Everything else that the company stores is there too, and strangers send emails.
	emailShare = 5

	// emailSpaceUnlimited is what they may take where nobody says how large the store is, as
	// of a bucket at a provider in a company without a storage limit: what the company's
	// artifacts get there.
	emailSpaceUnlimited = artifacts.DefaultCompanyBytes

	// emailSpaceKept is how long a node goes by what it last read of the store's size. It
	// moves when an administrator raises it, and each question is a round trip to the broker
	// that every decision about an email would make.
	emailSpaceKept = time.Minute

	// emailSpaceWait is how long one decision may wait for a new reading, where a last one is
	// at hand: a mail server gives the book five seconds for an email, its file among them.
	emailSpaceWait = 2 * time.Second
)

// emailBooks is the book of a process, and the rows' half of it that other nodes ask too.
type emailBooks struct {
	mu   sync.Mutex
	rows *emaildomain.Log
	book *emaildomain.Book
}

// emailSpace is how much room a node read that the files of emails have.
type emailSpace struct {
	mu    sync.Mutex
	bytes int64
	next  time.Time // when it is read again
	// failing is what the last read failed with, as the log said it.
	failing string
}

// last is what was read last, 0 for nothing yet, and whether the caller is to read it again: one
// of them is, every [emailSpaceKept], also after one that failed. All others go by the last one.
func (s *emailSpace) last() (bytes int64, due bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if due = s.bytes == 0 || !now.Before(s.next); due {
		s.next = now.Add(emailSpaceKept)
	}
	return s.bytes, due
}

// EmailBook is the book of all the company's emails, on every node, with email on or off: THE
// SAME ONE AT EVERY CALL, since it stores an email once that several connections bring together.
func (e *Engine) EmailBook() (*emaildomain.Book, error) {
	switch {
	case e.router == nil:
		return nil, errors.New("engine: the book of emails needs the estate router")
	case e.objects == nil:
		return nil, errNoObjectStore
	}
	b := &e.emailBooks
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.book != nil {
		return b.book, nil
	}
	files, err := emaildomain.NewSealedFiles(e.objects.store, e.emailKeys)
	if err != nil {
		return nil, err
	}
	b.book, err = emaildomain.NewBook(e.router.Emails(), files, &e.emailMoves)
	return b.book, err
}

// roomForEmail is how many bytes the files of all emails may take ([emailShare]): what this
// node read last, for as long as [emailSpaceKept] and for as long as it can't read it again,
// since a store that does not answer has not become smaller. One that never answered is an
// error, which has an email come again later.
//
// EVERY DECISION ABOUT AN EMAIL ASKS, many at once, but the end of a step and a deletion
// ([emaildomain.Options.Room]). A bucket that has lost its leader holds whoever asks it for as long as
// they can wait, so where a last reading is at hand one of them asks, for [emailSpaceWait] at most.
func (e *Engine) roomForEmail(ctx context.Context) (int64, error) {
	s := &e.emailSpace
	last, due := s.last()
	if !due {
		return last, nil
	}
	asking, stop := ctx, func() {}
	if last > 0 {
		asking, stop = context.WithTimeout(ctx, emailSpaceWait)
	}
	defer stop()
	size, known, err := e.fileStoreSize(asking)
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() == nil {
		s.failing = sayFailing(ctx, s.failing, err, "email_space_unread", "email_space_read",
			"how large the file store is could not be read, so agents' emails keep the room they had")
	}
	switch {
	case err != nil && last > 0:
		return last, nil
	case err != nil:
		return 0, fmt.Errorf("engine: read how large the file store is: %w", err)
	case known:
		s.bytes = max(size/emailShare, 1)
	default:
		s.bytes = emailSpaceUnlimited
	}
	return s.bytes, nil
}

// fileStoreSize is how many bytes all of the company's files may take together, and whether
// anybody says so: what the fleet's own bucket reserves, or the company's storage limit
// ([storageRoom]) where that is less.
func (e *Engine) fileStoreSize(ctx context.Context) (size int64, known bool, err error) {
	if e.objects == nil || e.backends == nil || e.backends.Fleet == nil {
		return 0, false, errNoObjectStore
	}
	usage, reserves, err := e.objects.store.Usage(ctx)
	if err != nil {
		return 0, false, err
	}
	limits, _, err := e.backends.Fleet.OperatorLimits(ctx)
	if err != nil {
		return 0, false, err
	}
	size, known = usage.MaxBytes, reserves && usage.MaxBytes > 0
	if most := limits.MaxStorageBytes; most != nil && (!known || *most < size) {
		size, known = *most, true
	}
	return size, known, nil
}
