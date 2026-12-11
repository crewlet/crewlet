package companyexport

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// FormatVersion is the archive layout's version, the manifest's `format`.
const FormatVersion = 1

// ManifestPath is where the manifest is written: last, so an archive holding
// one is whole.
const ManifestPath = "manifest.json"

// Entry is one file of the archive.
type Entry struct {
	// Path is where it is written, slash-separated, inside its section.
	Path string
	// Modified is when what it holds last changed.
	Modified time.Time
	// Open reads what it holds.
	Open func(ctx context.Context) (io.ReadCloser, error)
}

// Section is one top-level directory of the archive, and what fills it.
type Section interface {
	// Name is the directory, one lowercase word.
	Name() string
	// Entries hands each of its files to emit, in a stable order.
	Entries(ctx context.Context, emit func(Entry) error) error
}

// Manifest describes an archive: what it holds and what it leaves out.
type Manifest struct {
	Format        int           `json:"format"`
	Company       string        `json:"company"`
	CreatedAt     time.Time     `json:"created_at"`
	EngineVersion string        `json:"engine_version"`
	Sections      []SectionInfo `json:"sections"`
	LeftOut       []LeftOut     `json:"left_out"`
}

// SectionInfo is one section's directory, files and bytes.
type SectionInfo struct {
	Path  string `json:"path"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// LeftOut is what the archive does not hold, and why.
type LeftOut struct {
	What string `json:"what"`
	Why  string `json:"why"`
}

// leftOut is every kind of the company's state an archive never holds. Each is
// said in the manifest, so a reader knows the archive is not a backup.
var leftOut = []LeftOut{
	{"secrets and credentials", "The secret store, every credential in the company document, model " +
		"and integration sign-ins, MCP and integration grants, and SSH certificates are never exported; " +
		"the document's credentials are masked."},
	{"the keyring", "The keys everything sealed is sealed under stay with the deployment."},
	{"people's sign-in", "Passwords, second factors, sessions and invitations are the identity " +
		"directory's and are never exported."},
	{"private conversations", "Private rooms, groups and direct conversations, and each person's " +
		"Ask Crewlet conversations, are their members' alone and are never exported as rooms. An agent's " +
		"turns (history/) hold what it read and wrote, in the private rooms, groups and direct " +
		"conversations it took part in too, as an administrator already reads them in its turns."},
	{"executor sessions", "The harnesses' own transcripts of each turn are sealed for the seat that " +
		"ran it, and reading one is an audited read."},
	{"git repositories", "Clone them with git, or use `crewlet gitlet export`."},
	{"private datastore collections", "An artifact's private collections, each viewer's own page " +
		"state among them, are each writer's alone."},
	{"older turns", fmt.Sprintf("Each agent's turns are exported as far back as the event logs keep "+
		"them, %d days, read by each seat's handle today: a removed seat's turns, and a seat's under an "+
		"earlier handle, are not exported.", store.EventHistory/(24*time.Hour))},
}

// Write streams an archive of sections to w as a zip, the manifest last.
func Write(ctx context.Context, w io.Writer, company, engineVersion string, now time.Time,
	sections []Section) (Manifest, error) {

	z := zip.NewWriter(w)
	m := Manifest{Format: FormatVersion, Company: company, CreatedAt: now.UTC(),
		EngineVersion: engineVersion, LeftOut: slices.Clone(leftOut)}
	for _, s := range sections {
		info := SectionInfo{Path: s.Name() + "/"}
		err := s.Entries(ctx, func(e Entry) error {
			n, err := add(ctx, z, s.Name(), e)
			info.Files++
			info.Bytes += n
			return err
		})
		if err != nil {
			return Manifest{}, fmt.Errorf("companyexport: the %s section: %w", s.Name(), err)
		}
		m.Sections = append(m.Sections, info)
		if g, ok := s.(gapped); ok {
			for _, gap := range g.Gaps() {
				if !slices.Contains(m.LeftOut, gap) {
					m.LeftOut = append(m.LeftOut, gap)
				}
			}
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Manifest{}, fmt.Errorf("companyexport: encode the manifest: %w", err)
	}
	f, err := z.CreateHeader(&zip.FileHeader{Name: ManifestPath, Method: zip.Deflate, Modified: m.CreatedAt})
	if err != nil {
		return Manifest{}, fmt.Errorf("companyexport: write the manifest: %w", err)
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return Manifest{}, fmt.Errorf("companyexport: write the manifest: %w", err)
	}
	if err := z.Close(); err != nil {
		return Manifest{}, fmt.Errorf("companyexport: end the archive: %w", err)
	}
	return m, nil
}

// add writes one entry under its section, refusing a path that would leave it.
func add(ctx context.Context, z *zip.Writer, section string, e Entry) (int64, error) {
	clean := path.Clean(e.Path)
	if e.Path == "" || clean != e.Path || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") ||
		clean == ".." || clean == "." {
		return 0, fmt.Errorf("an entry's path %q is not a clean relative path", e.Path)
	}
	r, err := e.Open(ctx)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", e.Path, err)
	}
	defer func() { _ = r.Close() }()
	f, err := z.CreateHeader(&zip.FileHeader{Name: section + "/" + clean, Method: zip.Deflate,
		Modified: e.Modified.UTC()})
	if err != nil {
		return 0, fmt.Errorf("write %s: %w", e.Path, err)
	}
	n, err := io.Copy(f, r)
	if err != nil {
		return n, fmt.Errorf("copy %s: %w", e.Path, err)
	}
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	return n, nil
}
