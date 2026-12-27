package storeindex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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

// Build makes the list of the modules a store's folder names, fetching every
// package it lists. Every fault is reported, so one run says them all.
func Build(ctx context.Context, folder fs.FS, from Registry, now time.Time) (*Index, error) {
	files, err := fs.Glob(folder, "*.yaml")
	if err != nil {
		return nil, err
	}
	index := &Index{Format: Format, IssuedAt: now.UTC().Truncate(time.Second), Modules: []Entry{}}
	var faults []error
	for _, file := range files {
		e, err := entry(ctx, folder, file, from)
		if err != nil {
			faults = append(faults, fmt.Errorf("%s: %w", file, err))
			continue
		}
		index.Modules = append(index.Modules, e)
	}
	if err := errors.Join(faults...); err != nil {
		return nil, err
	}
	return index, index.check()
}

func entry(ctx context.Context, folder fs.FS, file string, from Registry) (Entry, error) {
	text, err := fs.ReadFile(folder, file)
	if err != nil {
		return Entry{}, err
	}
	var l listed
	decoder := yaml.NewDecoder(strings.NewReader(string(text)))
	decoder.KnownFields(true)
	if err = decoder.Decode(&l); err != nil {
		return Entry{}, err
	}
	at, err := registry.ParseReference(l.Source)
	switch {
	case err != nil:
		return Entry{}, err
	case at.Version != "":
		return Entry{}, errors.New("source names a version; list it under versions")
	case l.Publisher == "" || len(l.Versions) == 0:
		return Entry{}, errors.New("needs a publisher and at least one version")
	}
	e := Entry{Name: strings.TrimSuffix(path.Base(file), ".yaml"), Publisher: l.Publisher}
	for _, version := range slices.SortedFunc(maps.Keys(l.Versions), newerFirst) {
		v := l.Versions[version]
		files, d, err := fetched(ctx, from, at, v.Digest)
		switch {
		case err != nil:
			return Entry{}, fmt.Errorf("version %s: %w", version, err)
		case d.Name != e.Name || d.Version != version:
			return Entry{}, fmt.Errorf("version %s: the package says it is %s %s", version, d.Name, d.Version)
		}
		// AS THE NEWEST HAS THEM.
		if len(e.Versions) == 0 {
			e.Title, e.Summary, e.Category, e.Logo = d.Title, d.Summary, d.Category, string(files.Logo)
			named, _, _ := strings.Cut(strings.TrimSpace(string(files.Licence)), "\n")
			e.Readme, e.Licence = string(files.Readme), strings.TrimSpace(named)
		}
		e.Versions = append(e.Versions, Version{Version: version, Source: l.Source, Digest: v.Digest,
			Published: v.Published, Format: module.Format, Asks: asks.Of(d)})
	}
	return e, nil
}

func fetched(ctx context.Context, from Registry, at registry.Reference, digest string) (pack.Files, *module.Definition, error) {
	if !digestShape().MatchString(digest) {
		return pack.Files{}, nil, fmt.Errorf("%q is no digest; crewlet module push prints it", digest)
	}
	archive, err := from.Fetch(ctx, at, digest)
	if err != nil {
		return pack.Files{}, nil, err
	}
	files, err := pack.Read(archive)
	if err != nil {
		return pack.Files{}, nil, err
	}
	d, err := module.Parse(files.Definition)
	return files, d, err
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
