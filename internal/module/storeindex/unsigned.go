package storeindex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/module/pack"
)

// Unsigned reads a list that [Build] made where no key is, for [Seal] to sign. Whoever
// made it had strangers' packages open, so the folder decides all that it can: whose each
// module is, where it is, and the digest an engine fetches. Packages stay shut here, so
// the words a page shows are the file's. An engine that installs a module reads them, and
// what it asks for, from the package.
//
// The list is dated now: an engine takes no list older than the one it holds, so one dated
// next year would be the last it takes.
func Unsigned(file []byte, folder fs.FS, now time.Time) (*Index, error) {
	if len(file) > pack.MaxArchive {
		return nil, fmt.Errorf("the list is %d KB, and %d KB is the most an engine fetches", len(file)>>10, pack.MaxArchive>>10)
	}
	var index Index
	decoder := json.NewDecoder(bytes.NewReader(file))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&index); err != nil {
		return nil, fmt.Errorf("%w: %w", errShape, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: something follows it", errShape)
	}
	drafts, faults := draftsOf(folder)
	for _, e := range index.Modules {
		i := slices.IndexFunc(drafts, func(d *draft) bool { return d.Name == e.Name })
		if i < 0 {
			faults = append(faults, fmt.Errorf("the folder lists no module named %q", e.Name))
			continue
		}
		faults = append(faults, drafts[i].differs(e)...)
	}
	if err := errors.Join(faults...); err != nil {
		return nil, err
	}
	index.IssuedAt = now.UTC().Truncate(time.Second)
	return &index, index.check()
}

// differs is where e, of a list, is not as the folder has it.
func (d *draft) differs(e Entry) (faults []error) {
	if e.Publisher != d.Publisher {
		faults = append(faults, fmt.Errorf("%s: its publisher is %q, and %q on the list", d.file, d.Publisher, e.Publisher))
	}
	if !slices.IsSortedFunc(e.Versions, func(a, b Version) int { return newerFirst(a.Version, b.Version) }) {
		faults = append(faults, fmt.Errorf("%s: its versions are in another order on the list than the newest first", d.file))
	}
	for _, v := range e.Versions {
		if !slices.ContainsFunc(d.rows, func(r *row) bool {
			return r.Version.Version == v.Version && r.Source == v.Source && r.Digest == v.Digest && r.Published.Equal(v.Published)
		}) {
			faults = append(faults, fmt.Errorf("%s: it doesn't list %q of %s at %q with the digest %q, as the list does",
				d.file, v.Version, v.Published.Format(time.DateOnly), v.Source, v.Digest))
		}
	}
	return faults
}

// Whole refuses a list that goes without a version the folder names as publisher's. A
// store knows its own packages are there, so where one seems gone it is the registry that
// can't be believed, and nobody else's should be left out on its word.
func (x *Index) Whole(folder fs.FS, publisher string) error {
	drafts, faults := draftsOf(folder)
	theirs := 0
	for _, d := range drafts {
		if d.Publisher != publisher {
			continue
		}
		theirs++
		i := slices.IndexFunc(x.Modules, func(e Entry) bool { return e.Name == d.Name })
		for _, r := range d.rows {
			if i < 0 || !slices.ContainsFunc(x.Modules[i].Versions, func(v Version) bool { return v.Version == r.Version.Version }) {
				faults = append(faults, fmt.Errorf("%s: %s %s is not on the list, which has to hold every version of %s's",
					d.file, d.Name, r.Version.Version, publisher))
			}
		}
	}
	if theirs == 0 {
		faults = append(faults, fmt.Errorf("the folder lists nothing of %q", publisher))
	}
	return errors.Join(faults...)
}
