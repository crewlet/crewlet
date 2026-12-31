package storeindex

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

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

// listed is one file of a store's folder, `<name>.yaml`. What a page shows is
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

// patience is how long a build waits before it asks a registry again that did not
// answer, or had no such package. ONE PATIENCE FOR THE WHOLE BUILD: a registry that
// is away is away for every version, and waiting anew for each would take a long list
// an hour to say so. A minute outlasts a restart; an outage is for whoever runs it again.
func patience() []time.Duration {
	return []time.Duration{5 * time.Second, 15 * time.Second, 40 * time.Second}
}

// builder is one build of a list.
type builder struct {
	from     Registry
	programs Programs
	waits    []time.Duration // those left
}

// Build makes the list of the modules a store's folder names. It fetches every
// package it lists, reads it with the reader an install uses, and has programs
// compile what it brings. Every fault is reported, so one run says them all: a
// [Refusal], an [Unfetched], or one of the folder's own.
func Build(ctx context.Context, folder fs.FS, from Registry, programs Programs, now time.Time) (*Index, error) {
	files, err := fs.Glob(folder, "*.yaml")
	if err != nil {
		return nil, err
	}
	b := &builder{from: from, programs: programs, waits: patience()}
	index := &Index{Format: Format, IssuedAt: now.UTC().Truncate(time.Second), Modules: []Entry{}}
	var faults []error
	for _, file := range files {
		e, err := b.entry(ctx, folder, file)
		if err != nil {
			faults = append(faults, err)
			continue
		}
		index.Modules = append(index.Modules, e)
	}
	if err := errors.Join(faults...); err != nil {
		return nil, err
	}
	return index, index.check()
}

func (b *builder) entry(ctx context.Context, folder fs.FS, file string) (Entry, error) {
	l, at, err := read(folder, file)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", file, err)
	}
	e := Entry{Name: strings.TrimSuffix(path.Base(file), ".yaml"), Publisher: l.Publisher}
	var faults []error
	for _, version := range slices.SortedFunc(maps.Keys(l.Versions), newerFirst) {
		v := l.Versions[version]
		files, d, err := b.version(ctx, at, e.Name, version, v.Digest)
		if err != nil {
			faults = append(faults, fmt.Errorf("%s: %w", file, err))
			continue
		}
		// AS THE NEWEST HAS THEM.
		if len(e.Versions) == 0 {
			e.Title, e.Summary, e.Category, e.Logo = d.Title, d.Summary, d.Category, string(files.Logo)
			e.Readme, e.Licence = string(files.Readme), files.LicenceName()
		}
		e.Versions = append(e.Versions, Version{Version: version, Source: l.Source, Digest: v.Digest,
			Published: v.Published, Format: module.Format, Asks: asks.Of(d)})
	}
	return e, errors.Join(faults...)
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

// version is one listed version, held to all that a node holds it to before it
// runs it.
func (b *builder) version(ctx context.Context, at registry.Reference, name, version, digest string) (pack.Files, *module.Definition, error) {
	if !digestShape().MatchString(digest) {
		return pack.Files{}, nil, fmt.Errorf("version %s: %q is no digest; crewlet module push prints it", version, digest)
	}
	archive, err := b.fetch(ctx, at, digest)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		var answered string
		if no := (*registry.NotFound)(nil); errors.As(err, &no) {
			answered = " (it answered " + no.Answer + ")"
		}
		return pack.Files{}, nil, fmt.Errorf("version %s: %w with the digest %s%s: correct the digest (crewlet module push prints it), "+
			"or make the package public", version, err, digest, answered)
	case errors.Is(err, registry.ErrOtherBytes):
		return pack.Files{}, nil, fmt.Errorf("version %s: %w", version, err)
	case err != nil:
		return pack.Files{}, nil, &Unfetched{Module: name, Version: version, Why: err}
	}
	d, files, err := pack.Open(archive)
	switch {
	case err != nil:
		return pack.Files{}, nil, &Refusal{Module: name, Version: version, Why: err}
	case d.Name != name || d.Version != version:
		return pack.Files{}, nil, fmt.Errorf("version %s: the package says it is %s %s", version, d.Name, d.Version)
	case d.Program == nil:
		return files, d, nil
	}
	err = b.programs.Prepare(ctx, host.Program{Module: name, SHA256: d.Program.SHA256, Protocol: d.Program.Protocol,
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(files.Program)), nil }})
	var never *host.RunError
	switch {
	case errors.As(err, &never) && !host.Unready(err):
		return pack.Files{}, nil, &Refusal{Module: name, Version: version, Why: err}
	case err != nil:
		return pack.Files{}, nil, fmt.Errorf("version %s: this machine could not compile its program: %w", version, err)
	}
	return files, d, nil
}

// fetch asks again while a registry doesn't hand the package over and patience is
// left. NOT FOUND IS ASKED AGAIN TOO: a registry can say it for a moment of a package
// it has. One with other bytes has answered, and would answer the same again.
func (b *builder) fetch(ctx context.Context, at registry.Reference, digest string) ([]byte, error) {
	for {
		archive, err := b.from.Fetch(ctx, at, digest)
		if err == nil || errors.Is(err, registry.ErrOtherBytes) || len(b.waits) == 0 {
			return archive, err
		}
		wait := time.NewTimer(b.waits[0])
		b.waits = b.waits[1:]
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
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
