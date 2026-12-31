package executor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A PART OF A FILE ([memoryScope.Part]) is what a seat keeps of one its harness keeps much else in: the
// servers a run added, beside an account, a machine's ids and the directories somebody trusted. The rest
// is never stored, compared or logged, and a launch puts the part into the file as the box has it.
//
// NO SHELL PARTS ONE, so a listing passes it over ([memoryListScopes]) and the engine reads the file
// whole. What a listing answers of any other scope, what the setup left there, and a clear's and a
// restore's writes are each had here.

// filePart is how a part is had of its file and put into it.
type filePart struct {
	// At is where the file lies in box: "" where its side is another than inside, none of the box's to
	// read or change.
	At func(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, homeSide, error)

	// Of is the part of whole, the file's content, "" for no file, in one layout, so that one part is
	// one text however its harness lays it out: no file has an empty one, never "". With is whole with
	// part in its place, whole itself where it has that already. An error is a file no part is had of,
	// or put into.
	Of   func(paths Paths, whole string) (string, error)
	With func(paths Paths, whole, part string) (string, error)
}

// partedFile is the file a scope is a part of, as a box has it: at is "" for one that is not the box's or
// that it can't read, and part "" where none is had of whole.
type partedFile struct{ at, whole, part string }

// readPart is the file s is a part of, in box.
func (s memoryScope) readPart(ctx context.Context, box sandbox.Sandbox, paths Paths) (partedFile, error) {
	at, side, err := s.Part.At(ctx, box, paths)
	if err != nil || side != homeInside {
		return partedFile{}, err
	}
	whole, err := box.ReadFile(ctx, at)
	if setupRecordRefused(err) {
		return partedFile{}, nil
	}
	if err != nil {
		return partedFile{}, fmt.Errorf("executor: reading %s, which the seat keeps a part of: %w", at, err)
	}
	f := partedFile{at: at, whole: string(whole)}
	f.part, _ = s.Part.Of(paths, f.whole)
	return f, nil
}

// errNoPart is a file no part can be put into.
var errNoPart = errors.New("the file takes no part")

// putPart puts part in its place in f: [errNoPart] where it has none.
func (s memoryScope) putPart(ctx context.Context, box sandbox.Sandbox, paths Paths, f partedFile, part string) error {
	if f.at == "" {
		return errNoPart
	}
	whole, err := s.Part.With(paths, f.whole, part)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", errNoPart, err)
	case whole == f.whole:
		return nil
	}
	if err = box.WriteFile(ctx, f.at, []byte(whole)); err != nil {
		return fmt.Errorf("executor: writing %s, which the seat keeps a part of: %w", f.at, err)
	}
	return nil
}

// partScopes is each of row's scopes that is a part of a file, but for those of over.
func (row memoryStore) partScopes(over map[string]bool) []memoryScope {
	return slices.DeleteFunc(slices.Clone(row.Scopes),
		func(s memoryScope) bool { return s.Part == nil || over[s.stored()] })
}

// listParts adds to read each part of row's in box but those of over: an empty one too, since the file it
// is of stands without it, and "" for one that can't be had, which its format splits no more than that.
func (row memoryStore) listParts(ctx context.Context, box sandbox.Sandbox, paths Paths, over map[string]bool, read *memoryRead) error {
	for _, s := range row.partScopes(over) {
		f, err := s.readPart(ctx, box, paths)
		if err != nil {
			return err
		}
		if f.at == "" {
			read.unlisted = append(read.unlisted, s.stored())
			continue
		}
		read.files[s.stored()] = f.part
		if read.partOf == nil {
			read.partOf = map[string]partedFile{}
		}
		read.partOf[s.stored()] = f
	}
	return nil
}

// setupParts is the text of each part of row's the setup of box left, by its file's path under the home, none
// of over: none for an empty one, and unseen has each that can't be had.
func (row memoryStore) setupParts(ctx context.Context, box sandbox.Sandbox, paths Paths, over map[string]bool) (
	left map[string]string, unseen []string, err error) {
	left = map[string]string{}
	for _, s := range row.partScopes(over) {
		f, err := s.readPart(ctx, box, paths)
		if err != nil {
			return nil, nil, err
		}
		switch none, _ := s.Part.Of(paths, ""); f.part {
		case none:
		case "":
			unseen = append(unseen, s.stored())
		default:
			left[row.homeRel(paths, s.stored())] = f.part
		}
	}
	return left, unseen, nil
}

// clearParts has each part of row's in box, but those of alone, be what the setup left of it: what else is
// there is no owner's, as in any shared scope ([Runner.clearShared]). It answers setup without those, and
// each scope whose setup is lost: one whose file takes no part, or whose part neither the box nor its copy
// ([copySetup]) has any more, which is left empty.
func (row memoryStore) clearParts(ctx context.Context, box sandbox.Sandbox, paths Paths, setup map[string]setupFile,
	alone map[string]bool) (rest map[string]setupFile, lost map[string]bool, err error) {
	rest, lost = maps.Clone(setup), map[string]bool{}
	for _, s := range row.partScopes(alone) {
		f, err := s.readPart(ctx, box, paths)
		if err != nil {
			return nil, nil, err
		}
		home := row.homeRel(paths, s.stored())
		was, left := rest[home]
		delete(rest, home)
		want, _ := s.Part.Of(paths, "")
		if left && f.part != "" && executorkeep.FileDigest(f.part) == was.Digest {
			continue
		} else if left {
			var copied []byte
			if copied, err = box.ReadFile(ctx, path.Join(paths.memorySetupCopy(), home)); err != nil && !setupRecordRefused(err) {
				return nil, nil, fmt.Errorf("executor: reading what the box's setup left of %s: %w", home, err)
			}
			if err == nil && executorkeep.FileDigest(string(copied)) == was.Digest {
				want = string(copied)
			} else {
				lost[s.stored()] = true
			}
		}
		if err = s.putPart(ctx, box, paths, f, want); errors.Is(err, errNoPart) {
			lost[s.stored()] = true
		} else if err != nil {
			return nil, nil, err
		}
	}
	return rest, lost, nil
}
