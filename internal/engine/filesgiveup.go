package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// A STORE THAT IS GONE FOR GOOD holds the company's files up that were to come out of it, until somebody says that it is. It is asked for them
// some more times all the same (internal/objstore/move), so whoever gives up one that works loses nothing by it.

// StoreNotLeft is a store that somebody wants to give up and that the company's files aren't on their way out of: Why says so, in a sentence
// without its full stop that says what to do.
type StoreNotLeft struct{ Store, Why string }

func (e *StoreNotLeft) Error() string {
	return fmt.Sprintf("engine: nothing waits for the object store %q: %s", e.Store, e.Why)
}

// StoreGivenUp is what it comes to that somebody gives an object store up.
type StoreGivenUp struct {
	// Store is which one, as a node's `objects.backend` in the fleet names it, "" for one that the fleet's record of where the files are
	// doesn't name, and Again whether it was given up before.
	Store string `json:"store"`
	Again bool   `json:"again"`

	// Files is what becomes of the company's files without it, in sentences.
	Files string `json:"files"`
}

// GiveUp has the company's files go on without what store doesn't give back, one that they are on their way out of. With check it only says what
// that comes to. [FleetSettings.Said] says how far they are.
func (s *FleetSettings) GiveUp(ctx context.Context, store string, check bool) (StoreGivenUp, error) {
	fleet, out := s.e.backends.Fleet, StoreGivenUp{}
	for range recordTries {
		record, found, err := fleet.ObjectBackends(ctx)
		if err != nil {
			return out, fmt.Errorf("%w: %w", ErrFleetSettingsUnread, err)
		}
		if found && slices.ContainsFunc(record.Named(), func(b coord.ObjectBackend) bool { return storeNamed(b) == store }) {
			out.Store = store
		}
		without, left := move.GiveUp(record, store, objectStoreNamed)
		if !left {
			return out, &StoreNotLeft{store, notLeft(record, store)}
		}
		out.Again = isGivenUp(record, store)
		out.Files = cmp.Or(out.Files, s.e.filesWithout(ctx, record, store))
		if check || out.Again {
			return out, nil
		}
		if err = stillAsks(ctx); err != nil {
			return out, err
		}
		if _, ok, err := fleet.SetObjectBackends(ctx, without); err != nil {
			return out, fmt.Errorf("%w: %w", ErrFleetSettingsUnanswered, err)
		} else if ok {
			return out, nil
		}
	}
	return out, ErrFleetSettingsMoved
}

// notLeft is why nobody can give store up as record stands, in [StoreNotLeft.Why]'s words.
func notLeft(record coord.ObjectBackends, store string) string {
	switch {
	case storeNamed(record.In) == store:
		return "the company's new files go there. Say where they are to go instead (`crewlet fleet set store.objects.…`): give it up once " +
			"the files that are there are on their way out of it"
	case record.Next != nil && storeNamed(*record.Next) == store:
		return "no file went there yet. Say where they are to go instead (`crewlet fleet set store.objects.…`)"
	case len(record.Also) == 0:
		return "the company's files are all in " + storeNamed(record.In)
	}
	left := make([]words.Said, len(record.Also))
	for i, b := range record.Also {
		left[i] = words.Said(storeNamed(b))
	}
	return "the company's files are on their way out of " + words.And(left)
}

// isGivenUp reports whether record has store given up already.
func isGivenUp(record coord.ObjectBackends, store string) bool {
	for _, b := range record.Also {
		if storeNamed(b) == store {
			return b.GivenUp
		}
	}
	return false
}

// filesWithout is what becomes of the company's files without store, in sentences: how many the one that new files go into lacks, as far as this
// node finds within [filesCheckWait], and that the rest is lost.
func (e *Engine) filesWithout(ctx context.Context, record coord.ObjectBackends, store string) string {
	ctx, cancel := context.WithTimeout(ctx, filesCheckWait)
	defer cancel()
	into := storeSaid(record.In)
	rest := fmt.Sprintf(" %s is asked for them %d times all the same, %s apart: what it gives back is copied, and the rest is lost.",
		store, move.Tries, statelog.SpokenSpan(move.Again))
	in, open := e.backends.Objects.Reached(storeNamed(record.In))
	if !open {
		return fmt.Sprintf("How many files aren't in %s yet can't be told: this node doesn't reach it.", into) + rest
	}
	lacks, first, unanswered := 0, "", ""
	unread, err := e.filesNamed().Lacking(ctx, in, func(ref objstore.Reference, open bool) error {
		name := cmp.Or(ref.NamedBy, ref.Object.Key.Name())
		if open { // It may be there.
			unanswered = cmp.Or(unanswered, name)
			return nil
		}
		lacks++
		first = cmp.Or(first, name)
		return nil
	})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		unread = "to find it out takes longer than " + statelog.SpokenSpan(filesCheckWait)
	case err != nil:
		unread = err.Error()
	case unread == "" && unanswered != "":
		unread = fmt.Sprintf("it doesn't answer for %q", unanswered)
	}
	switch {
	case unread != "" && lacks == 0:
		return fmt.Sprintf("How many files aren't in %s yet can't be told: %s.", into, unread) + rest
	case lacks == 0:
		return fmt.Sprintf("Every file that the company's records name is in %s already, so none is lost.", into)
	}
	count := words.Count(lacks, "file", "files")
	if unread != "" {
		count = "at least " + count
	}
	return fmt.Sprintf("Not in %s yet: %s that the company's records name, %q among them.", into, count, first) + rest
}

// storeSaid is [filesSaid] of an entry of the fleet's record.
func storeSaid(b coord.ObjectBackend) string {
	o, err := storeObjectsOf(b)
	if err != nil {
		return storeNamed(b)
	}
	return filesSaid(o)
}

// filesWait is what the files wait for by at, and beside a store that doesn't answer what somebody can do about one that is gone: always whole, so a
// store whose name would leave no room for the reason is one that the command itself names.
func filesWait(at move.Progress) string {
	more := ""
	if at.Silent != "" {
		more = fmt.Sprintf(". If %s is gone for good, `crewlet objects give-up %s` has them go on without it", at.Silent, shellword.Word(at.Silent))
	}
	if coord.TextBytes(more) > coord.MaxFilesMoveWaitsBytes/2 {
		more = ". If that store is gone for good, `crewlet objects give-up` has them go on without it"
	}
	return coord.FitText(at.Waits, coord.MaxFilesMoveWaitsBytes-coord.TextBytes(more)) + more
}
