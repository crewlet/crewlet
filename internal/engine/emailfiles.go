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
	read  time.Time
	// failing is what the last read failed with, as the log said it.
	failing string
}

// EmailBook is the book of all the company's emails, THE SAME ONE AT EVERY CALL and on every
// node, with email on or off.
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
func (e *Engine) roomForEmail(ctx context.Context) (int64, error) {
	s := &e.emailSpace
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bytes > 0 && time.Since(s.read) < emailSpaceKept {
		return s.bytes, nil
	}
	size, known, err := e.fileStoreSize(ctx)
	if ctx.Err() == nil {
		s.failing = sayFailing(ctx, s.failing, err, "email_space_unread", "email_space_read",
			"how large the file store is could not be read, so agents' emails keep the room they had")
	}
	switch {
	case err != nil && s.bytes > 0:
		return s.bytes, nil
	case err != nil:
		return 0, fmt.Errorf("engine: read how large the file store is: %w", err)
	case known:
		s.bytes = max(size/emailShare, 1)
	default:
		s.bytes = emailSpaceUnlimited
	}
	s.read = time.Now()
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
