package storeindex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/module"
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
		return nil, tooLong(len(file))
	}
	var written Index
	decoder := json.NewDecoder(bytes.NewReader(file))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&written); err != nil {
		return nil, fmt.Errorf("%w: %w", errShape, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: something follows it", errShape)
	}
	drafts, faults := draftsOf(folder)
	if len(written.Modules) == 0 && len(drafts) > 0 {
		faults = append(faults, errors.New("the list is empty, and the folder is not"))
	}
	index := &Index{Format: written.Format, IssuedAt: now.UTC().Truncate(time.Second), Modules: []Entry{}}
	for _, e := range written.Modules {
		if !slices.ContainsFunc(drafts, func(d *draft) bool { return d.Name == e.Name }) {
			faults = append(faults, fmt.Errorf("the folder lists no module named %q", e.Name))
		}
	}
	for _, d := range drafts {
		for _, e := range written.Modules {
			if e.Name == d.Name {
				signable, wrong := d.signable(e)
				index.Modules, faults = append(index.Modules, signable), append(faults, wrong...)
			}
		}
	}
	if err := errors.Join(faults...); err != nil {
		return nil, err
	}
	return index, index.check()
}

// signable is e as the folder has it, with the words of e, and where the two differ.
func (d *draft) signable(e Entry) (_ Entry, faults []error) {
	if e.Publisher != d.Publisher {
		faults = append(faults, fmt.Errorf("%s: its publisher is %q, and %q on the list", d.file, d.Publisher, e.Publisher))
	}
	// They are one line in a package, and a second one in a log could pass for a command.
	for _, line := range []string{e.Title, e.Summary, e.Licence} {
		if strings.ContainsFunc(line, unicode.IsControl) {
			faults = append(faults, fmt.Errorf("%s: %.80q on the list is not one line", d.file, line))
		}
	}
	if !slices.IsSortedFunc(e.Versions, func(a, b Version) int { return newerFirst(a.Version, b.Version) }) {
		faults = append(faults, fmt.Errorf("%s: its versions are in another order on the list than the newest first", d.file))
	}
	versions := e.Versions
	e.Versions = nil
	for _, v := range versions {
		i := slices.IndexFunc(d.rows, func(r *row) bool {
			return r.Version.Version == v.Version && r.Source == v.Source && r.Digest == v.Digest && r.Published.Equal(v.Published)
		})
		switch {
		case i < 0:
			faults = append(faults, fmt.Errorf("%s: it doesn't list %q of %s at %q with the digest %q, as the list does",
				d.file, v.Version, v.Published.Format(time.DateOnly), v.Source, v.Digest))
			continue
		case v.Format > module.Format:
			// Every engine would pass over it and offer an older one.
			faults = append(faults, fmt.Errorf("%s: %s is in format %d on the list, and this engine writes none above %d",
				d.file, v.Version, v.Format, module.Format))
		}
		own := d.rows[i].Version
		own.Format, own.Asks = v.Format, v.Asks
		e.Versions = append(e.Versions, own)
	}
	return e, faults
}

// Missing is a version that a store's folder lists and its list goes without.
type Missing struct{ Publisher, Module, Version string }

// Missing is all that the folder lists and x has not.
func (x *Index) Missing(folder fs.FS) ([]Missing, error) {
	drafts, faults := draftsOf(folder)
	var missing []Missing
	for _, d := range drafts {
		i := slices.IndexFunc(x.Modules, func(e Entry) bool { return e.Name == d.Name })
		for _, r := range d.rows {
			if i < 0 || !slices.ContainsFunc(x.Modules[i].Versions, func(v Version) bool { return v.Version == r.Version.Version }) {
				missing = append(missing, Missing{Publisher: d.Publisher, Module: d.Name, Version: r.Version.Version})
			}
		}
	}
	return missing, errors.Join(faults...)
}

// Whole refuses a list that goes without a version the folder names as publisher's. A
// store knows its own packages are there, so where one seems gone it is the registry that
// can't be believed, and nobody else's should be left out on its word.
func (x *Index) Whole(folder fs.FS, publisher string) error {
	missing, err := x.Missing(folder)
	if err != nil {
		return err
	}
	var faults []error
	if drafts, _ := draftsOf(folder); !slices.ContainsFunc(drafts, func(d *draft) bool { return d.Publisher == publisher }) {
		faults = append(faults, fmt.Errorf("the folder lists nothing of %q", publisher))
	}
	for _, m := range missing {
		if m.Publisher == publisher {
			faults = append(faults, fmt.Errorf("%s %s is not on the list, which has to hold every version of %s's", m.Module, m.Version, publisher))
		}
	}
	return errors.Join(faults...)
}
