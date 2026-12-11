package companyexport

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// read is the level every section reads at: what this node holds, like a
// backup's copy, a moment and not an instant.
var read = statelog.Freshness{Level: statelog.ReadStale}

// text is an entry holding b.
func text(path string, modified time.Time, b []byte) Entry {
	return Entry{Path: path, Modified: modified, Open: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(b)), nil
	}}
}

// documentSection is the company document, every credential masked.
type documentSection struct {
	company *config.Company
	at      time.Time
}

// DocumentSection is `company/company.yaml`: the company document as
// `crewlet config export -redact` writes it, so no credential leaves.
func DocumentSection(company *config.Company, at time.Time) Section {
	return documentSection{company: company, at: at}
}

func (documentSection) Name() string { return "company" }

func (s documentSection) Entries(_ context.Context, emit func(Entry) error) error {
	raw, err := config.EncodeCompanyYAML(s.company.Redact())
	if err != nil {
		return fmt.Errorf("encode the company document: %w", err)
	}
	return emit(text("company.yaml", s.at, raw))
}

// agentsSection is each agent seat's block and instructions.
type agentsSection struct {
	company *config.Company
	at      time.Time
}

// AgentsSection is `agents/<handle>/`: each agent seat's block of the
// document, masked, as `agent.yaml`, and what reaches its prompt (goal,
// backstory, responsibilities and guidelines) as `instructions.md`.
func AgentsSection(company *config.Company, at time.Time) Section {
	return agentsSection{company: company, at: at}
}

func (agentsSection) Name() string { return "agents" }

func (s agentsSection) Entries(_ context.Context, emit func(Entry) error) error {
	for role := range s.company.Redact().EachRole() {
		if role.Kind == org.KindHuman {
			continue
		}
		handle := role.Handle
		if handle == "" {
			handle = org.Slugify(role.Name)
		}
		block, err := yaml.Marshal(role)
		if err != nil {
			return fmt.Errorf("encode the seat %s: %w", handle, err)
		}
		if err := emit(text(handle+"/agent.yaml", s.at, block)); err != nil {
			return err
		}
		if err := emit(text(handle+"/instructions.md", s.at, instructions(role))); err != nil {
			return err
		}
	}
	return nil
}

// instructions is what reaches a seat's prompt from its block, as Markdown.
func instructions(r *config.Role) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", r.Name)
	for _, part := range []struct {
		title string
		text  string
		list  []string
	}{
		{"Goal", r.Goal, nil}, {"Backstory", r.Backstory, nil},
		{"Responsibilities", "", r.Responsibilities}, {"Behavioral guidelines", "", r.BehavioralGuidelines},
	} {
		if part.text == "" && len(part.list) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n", part.title)
		if part.text != "" {
			b.WriteString(strings.TrimSpace(part.text) + "\n")
		}
		for _, item := range part.list {
			b.WriteString("- " + strings.TrimSpace(item) + "\n")
		}
	}
	return []byte(b.String())
}

// Pages is the company's pages, as the knowledge base reads them.
type Pages interface {
	Containers(ctx context.Context, fresh statelog.Freshness) ([]doclet.ContainerListing, error)
	List(ctx context.Context, f doclet.Filter, fresh statelog.Freshness) (doclet.Listing, error)
	Get(ctx context.Context, ref string, fresh statelog.Freshness) (doclet.Detail, error)
}

type pagesSection struct{ pages Pages }

// PagesSection is `pages/<container>/<id>.md`: every live page, its title
// as the heading, tool-skill pages included.
func PagesSection(p Pages) Section { return pagesSection{pages: p} }

func (pagesSection) Name() string { return "pages" }

func (s pagesSection) Entries(ctx context.Context, emit func(Entry) error) error {
	containers, err := s.pages.Containers(ctx, read)
	if err != nil {
		return err
	}
	for _, c := range containers {
		f := doclet.Filter{Container: c.Key, Limit: doclet.MaxLimit}
		for {
			listing, err := s.pages.List(ctx, f, read)
			if err != nil {
				return err
			}
			for _, summary := range listing.Pages {
				if summary.Folder {
					continue
				}
				detail, err := s.pages.Get(ctx, summary.ID, read)
				if err != nil {
					return err
				}
				page := detail.Page
				if page.TrashedAt != nil {
					continue
				}
				body := "# " + page.Title + "\n\n" + page.Body + "\n"
				if err := emit(text(c.Key+"/"+page.ID+".md", page.UpdatedAt, []byte(body))); err != nil {
					return err
				}
			}
			if listing.After == "" {
				break
			}
			f.After = listing.After
		}
	}
	return nil
}

// Files is every project's files, as the tracker reads them.
type Files interface {
	EveryFile(ctx context.Context, after worklet.FileCursor, fresh statelog.Freshness) (
		[]worklet.File, worklet.FileCursor, error)
}

type filesSection struct {
	files Files
	store *objstore.Store
}

// FilesSection is `files/<project>/<path>`: every project's files, each
// read from the store and checked against its row's digest as it is copied.
func FilesSection(f Files, store *objstore.Store) Section {
	return filesSection{files: f, store: store}
}

func (filesSection) Name() string { return "files" }

func (s filesSection) Entries(ctx context.Context, emit func(Entry) error) error {
	var at worklet.FileCursor
	for {
		page, next, err := s.files.EveryFile(ctx, at, read)
		if err != nil {
			return err
		}
		for _, f := range page {
			object, ok := f.Content()
			if !ok {
				continue
			}
			err := emit(Entry{Path: f.Project + "/" + f.Path, Modified: f.UpdatedAt,
				Open: func(ctx context.Context) (io.ReadCloser, error) { return s.store.Open(ctx, object) }})
			if err != nil {
				return err
			}
		}
		if next == (worklet.FileCursor{}) {
			return nil
		}
		at = next
	}
}
