package modulecatalog

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

// listed is one file of a catalog's folder, `<name>.yaml`. What a page shows is
// read out of the package, so the two can't come to differ.
type listed struct {
	Publisher string `yaml:"publisher"`
	Source    string `yaml:"source"`
	// Versions are the listed ones, by their numbers.
	Versions map[string]struct {
		Digest    string    `yaml:"digest"`
		Published time.Time `yaml:"published"`
	} `yaml:"versions"`
}

// Programs makes a module's program ready to run, as a node does before it asks it
// anything, and says why of one that can never run ([host.Host]).
type Programs interface {
	Prepare(ctx context.Context, p host.Program) error
}

// Refusal is a listed version this build can't run: one its reader refuses, or
// whose program a node could not start.
type Refusal struct {
	Module, Version string
	Why             error
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("this engine refuses %s %s: %v", r.Module, r.Version, r.Why)
}

func (r *Refusal) Unwrap() error { return r.Why }

// Unfetched is a listed version whose registry did not answer, which says nothing
// of whether this build could run it, nor of the list.
type Unfetched struct {
	Module, Version string
	Why             error
}

func (u *Unfetched) Error() string {
	return fmt.Sprintf("could not fetch %s %s: %v", u.Module, u.Version, u.Why)
}

func (u *Unfetched) Unwrap() error { return u.Why }

// Packages is where a build reads packages ([registry.Client]).
type Packages interface {
	Fetch(ctx context.Context, r registry.Reference, digest string) ([]byte, error)
	Find(ctx context.Context, r registry.Reference, digest string) error
}

// Options is how a list is made. The zero value reads every version and passes over
// none, as a check does.
type Options struct {
	// Last is the catalog as it was published before ([Reader.Index]). What it says of a
	// version at the same address and digest is taken over, and the package is not read again
	// unless the list needs more of it than that.
	Last *Index

	// LeaveOut goes without a version whose registry has no such package any more, so that
	// no author's clean-up keeps the list from everybody else. Without it that is a fault.
	LeaveOut bool

	// Log hears, a line each, of every version that is read and every one left out.
	Log func(line string)
}

// patience is how long a build waits before it asks a registry again. A minute outlasts a
// restart; an outage is for whoever runs it again.
func patience() []time.Duration {
	return []time.Duration{5 * time.Second, 15 * time.Second, 40 * time.Second}
}

const (
	// findAtOnce and findWithin bound the questions whether packages are still there.
	findAtOnce = 8
	findWithin = 5 * time.Minute
)

// builder is one build of a list.
type builder struct {
	from     Packages
	programs Programs
	log      func(string)

	// waits are those left for a registry that does not answer. ONE PATIENCE FOR THE WHOLE
	// BUILD: one that is away is away for every version, and waiting anew for each would take
	// a long list an hour to say so.
	waits []time.Duration
}

// draft is one file of the folder on its way to an [Entry].
type draft struct {
	Entry

	file string
	at   registry.Reference
	rows []*row
}

// row is one listed version, as the folder says it.
type row struct {
	Version

	of *draft

	// taken is whether Format and Asks are the last list's, and page the words of a package
	// this build read, or of the one the last list had them from. wanted is whether the list
	// needs more of it than was taken.
	taken, wanted bool
	page          *Entry

	gone, err error
}

// Build makes the list of the modules a catalog's folder names. It reads every package that
// o has no other word on with the reader an install uses, and has programs compile what it
// brings. Every fault is reported, so one run says them all: a [Refusal], an [Unfetched],
// or one of the folder's own.
func Build(ctx context.Context, folder fs.FS, from Packages, programs Programs, now time.Time, o Options) (*Index, error) {
	b := &builder{from: from, programs: programs, log: o.Log, waits: patience()}
	if b.log == nil {
		b.log = func(string) {}
	}
	drafts, faults := draftsOf(folder)
	var unread, taken []*row
	for _, d := range drafts {
		d.takeOver(o.Last)
		for _, r := range d.rows {
			if r.taken {
				taken = append(taken, r)
			} else {
				unread = append(unread, r)
			}
		}
	}
	unread = append(unread, b.find(ctx, taken)...)
	b.readAll(ctx, unread)
	for rows := unsaid(drafts); len(rows) > 0; rows = unsaid(drafts) {
		b.readAll(ctx, rows)
	}
	// What an end cut off is neither read nor gone.
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	index := &Index{Format: Format, IssuedAt: now.UTC().Truncate(time.Second), Modules: []Entry{}}
	for _, d := range drafts {
		e, err := b.entry(d, o.LeaveOut)
		if err != nil {
			faults = append(faults, err)
		} else if len(e.Versions) > 0 {
			index.Modules = append(index.Modules, e)
		}
	}
	if err := errors.Join(faults...); err != nil {
		return nil, err
	}
	return index, index.check()
}

// draftsOf is every file of the folder, in order, each with its versions, the newest first.
func draftsOf(folder fs.FS) (drafts []*draft, faults []error) {
	files, err := fs.Glob(folder, "*.yaml")
	if err != nil {
		return nil, []error{err}
	}
	for _, file := range files {
		l, at, err := read(folder, file)
		if err != nil {
			faults = append(faults, fmt.Errorf("%s: %w", file, err))
			continue
		}
		d := &draft{file: file, at: at, Entry: Entry{Name: strings.TrimSuffix(path.Base(file), ".yaml"), Publisher: l.Publisher}}
		if d.Name == Tag {
			faults = append(faults, fmt.Errorf("%s: a catalog can't list a module named %s: its files would stand where the list does", file, Tag))
			continue
		}
		for _, version := range slices.SortedFunc(maps.Keys(l.Versions), newerFirst) {
			v := l.Versions[version]
			d.rows = append(d.rows, &row{of: d, Version: Version{Release: Release{Version: version, Source: l.Source, Digest: v.Digest, Published: v.Published}}})
		}
		drafts = append(drafts, d)
	}
	return drafts, faults
}

// takeOver fills in what last says of d's versions.
func (d *draft) takeOver(last *Index) {
	if last == nil || last.Format != Format {
		return
	}
	i := slices.IndexFunc(last.Modules, func(e Entry) bool { return e.Name == d.Name })
	if i < 0 {
		return
	}
	had := last.Modules[i]
	shown := newest(had.Versions, module.Format)
	for _, r := range d.rows {
		j := slices.IndexFunc(had.Versions, func(v Version) bool {
			return v.Version == r.Version.Version && v.Source == r.Source && v.Digest == r.Digest
		})
		if j < 0 || had.Versions[j].Format > module.Format {
			continue
		}
		r.taken, r.Format, r.Asks = true, had.Versions[j].Format, had.Versions[j].Asks
		if j == shown {
			r.page = &had
		}
	}
}

// there is the rows of d whose packages are not gone.
func (d *draft) there() (rows []*row, all []Release) {
	for _, r := range d.rows {
		if r.gone == nil {
			rows, all = append(rows, r), append(all, r.Release)
		}
	}
	return rows, all
}

// unsaid is every version that is offered and that the list lacks a word of: what it asks
// for, or, for the one this build would be offered, what its module's page says. Where the
// one offered before is gone or was taken off, the next one down has to be read.
func unsaid(drafts []*draft) (rows []*row) {
	for _, d := range drafts {
		there, all := d.there()
		if slices.ContainsFunc(there, func(r *row) bool { return r.err != nil }) {
			continue
		}
		shown := newest(all, module.Format)
		for _, i := range offered(all) {
			if r := there[i]; r.Asks == nil || i == shown && r.page == nil {
				r.wanted = true
				rows = append(rows, r)
			}
		}
	}
	return rows
}

// find asks whether the packages of rows are still there, and answers those that are not,
// for [builder.readAll] to have the last word on. NO ANSWER IS NO WORD ON A PACKAGE, here
// and there: what the last list says of it stands.
func (b *builder) find(ctx context.Context, rows []*row) []*row {
	ctx, cancel := context.WithTimeout(ctx, findWithin)
	defer cancel()
	there := make([]bool, len(rows))
	var asking errgroup.Group
	asking.SetLimit(findAtOnce)
	for i, r := range rows {
		asking.Go(func() error {
			there[i] = !errors.Is(b.from.Find(ctx, r.of.at, r.Digest), registry.ErrNotFound)
			return nil
		})
	}
	_ = asking.Wait()
	var gone []*row
	for i, r := range rows {
		if !there[i] {
			gone = append(gone, r)
		}
	}
	return gone
}

// readAll reads each row's package. NOT FOUND IS ASKED AGAIN, for all of them together: a
// registry can say it for a moment of a package it has, and one that is gone for good must
// not use up the time another needs.
func (b *builder) readAll(ctx context.Context, rows []*row) {
	waits := patience()
	for {
		for _, r := range rows {
			b.read(ctx, r)
		}
		rows = slices.DeleteFunc(rows, func(r *row) bool { return r.gone == nil })
		if len(rows) == 0 || len(waits) == 0 || !pause(ctx, waits[0]) {
			return
		}
		waits = waits[1:]
	}
}

// pause waits, and is false where ctx ended first.
func pause(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// entry is d as the list has it, with no version where all of them are left out.
func (b *builder) entry(d *draft, leaveOut bool) (Entry, error) {
	e := d.Entry
	var faults []error
	for _, r := range d.rows {
		switch {
		case r.err != nil:
			faults = append(faults, fmt.Errorf("%s: %w", d.file, r.err))
		case r.gone != nil && leaveOut:
			b.log(fmt.Sprintf("left out %s %s: %v", d.Name, r.Version.Version, r.gone))
		case r.gone != nil:
			faults = append(faults, fmt.Errorf("%s: version %s: %w: correct the digest (crewlet module push prints it), "+
				"or make the package public", d.file, r.Version.Version, r.gone))
		}
	}
	rows, all := d.there()
	if len(faults) > 0 || len(rows) == 0 {
		return e, errors.Join(faults...)
	}
	shown := offered(all)
	for i, r := range rows {
		v := Version{Release: r.Release}
		if slices.Contains(shown, i) {
			v.Asks = r.Asks
		}
		e.Versions = append(e.Versions, v)
	}
	page := rows[newest(all, module.Format)].page
	e.Title, e.Summary, e.Category, e.Logo = page.Title, page.Summary, page.Category, page.Logo
	e.Readme, e.Licence = page.Readme, page.Licence
	return e, nil
}

// read is one file of the folder, and the address its packages are at.
func read(folder fs.FS, file string) (listed, registry.Reference, error) {
	var l listed
	text, err := fs.ReadFile(folder, file)
	if err != nil {
		return l, registry.Reference{}, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(text))
	decoder.KnownFields(true)
	if err = decoder.Decode(&l); err != nil {
		return l, registry.Reference{}, err
	}
	at, err := registry.ParseReference(l.Source)
	switch {
	case err != nil:
	case at.Version != "":
		err = errors.New("source names a version; list it under versions")
	case l.Publisher == "" || len(l.Versions) == 0:
		err = errors.New("needs a publisher and at least one version")
	}
	return l, at, err
}

// read fetches one version's package and holds it to all that a node holds it to before it
// runs it.
func (b *builder) read(ctx context.Context, r *row) {
	name, version := r.of.Name, r.Version.Version
	r.gone, r.err = nil, nil
	if !digestShape().MatchString(r.Digest) {
		r.err = fmt.Errorf("version %s: %q is no digest; crewlet module push prints it", version, r.Digest)
		return
	}
	archive, err := b.fetch(ctx, r.of.at, r.Digest)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		r.gone = fmt.Errorf("%w with the digest %s", registry.ErrNotFound, r.Digest)
		if no := (*registry.NotFound)(nil); errors.As(err, &no) {
			r.gone = fmt.Errorf("%w (it answered %s)", r.gone, no.Answer)
		}
		return
	case errors.Is(err, registry.ErrOtherBytes):
		r.err = fmt.Errorf("version %s: %w", version, err)
		return
	case err != nil && r.taken && !r.wanted:
		return
	case err != nil:
		r.err = &Unfetched{Module: name, Version: version, Why: err}
		return
	}
	d, files, err := b.open(ctx, name, version, archive)
	if err != nil {
		r.err = err
		return
	}
	b.log(fmt.Sprintf("read %s %s", name, version))
	wants := asks.Of(d)
	r.Format, r.Asks = module.Format, &wants
	r.page = &Entry{Title: d.Title, Summary: d.Summary, Category: d.Category, Logo: string(files.Logo),
		Readme: string(files.Readme), Licence: files.LicenceName()}
}

func (b *builder) open(ctx context.Context, name, version string, archive []byte) (*module.Definition, pack.Files, error) {
	d, files, err := pack.Open(archive)
	switch {
	case err != nil:
		return nil, pack.Files{}, &Refusal{Module: name, Version: version, Why: err}
	case d.Name != name || d.Version != version:
		return nil, pack.Files{}, fmt.Errorf("version %s: the package says it is %s %s", version, d.Name, d.Version)
	case d.Program == nil:
		return d, files, nil
	}
	err = b.programs.Prepare(ctx, host.Program{Module: name, SHA256: d.Program.SHA256, Protocol: d.Program.Protocol,
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(files.Program)), nil }})
	var never *host.RunError
	switch {
	case errors.As(err, &never) && !host.Unready(err):
		return nil, pack.Files{}, &Refusal{Module: name, Version: version, Why: err}
	case err != nil:
		return nil, pack.Files{}, fmt.Errorf("version %s: this machine could not compile its program: %w", version, err)
	}
	return d, files, nil
}

// fetch asks again while a registry doesn't answer and patience is left. One that has no
// such package, or other bytes, has answered.
func (b *builder) fetch(ctx context.Context, at registry.Reference, digest string) ([]byte, error) {
	for {
		archive, err := b.from.Fetch(ctx, at, digest)
		if err == nil || errors.Is(err, registry.ErrNotFound) || errors.Is(err, registry.ErrOtherBytes) || len(b.waits) == 0 {
			return archive, err
		}
		wait := b.waits[0]
		b.waits = b.waits[1:]
		if !pause(ctx, wait) {
			return nil, context.Cause(ctx)
		}
	}
}

// newerFirst orders versions, three numbers and maybe a suffix, as semantic
// versioning does: a suffix comes before the finished version.
func newerFirst(a, b string) int {
	numbersA, suffixA, _ := strings.Cut(a, "-")
	numbersB, suffixB, _ := strings.Cut(b, "-")
	if c := slices.Compare(numbers(numbersB), numbers(numbersA)); c != 0 {
		return c
	}
	if (suffixA == "") != (suffixB == "") {
		return cmp.Compare(len(suffixA), len(suffixB))
	}
	return cmp.Compare(suffixB, suffixA)
}

func numbers(s string) []uint64 {
	var out []uint64
	for part := range strings.SplitSeq(s, ".") {
		n, _ := strconv.ParseUint(part, 10, 64)
		out = append(out, n)
	}
	return out
}
