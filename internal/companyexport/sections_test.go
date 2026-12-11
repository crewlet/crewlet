package companyexport

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

type fakePages struct{ pages map[string][]doclet.Page }

func (f fakePages) Containers(context.Context, statelog.Freshness) ([]doclet.ContainerListing, error) {
	var out []doclet.ContainerListing
	for key := range f.pages {
		out = append(out, doclet.ContainerListing{Container: doclet.Container{Key: key}})
	}
	return out, nil
}

// List answers one page of one at a time, so a section that reads only the
// first page misses pages.
func (f fakePages) List(_ context.Context, filter doclet.Filter, _ statelog.Freshness) (doclet.Listing, error) {
	all := f.pages[filter.Container]
	i := 0
	for i < len(all) && filter.After != "" && all[i].ID <= filter.After {
		i++
	}
	if i == len(all) {
		return doclet.Listing{}, nil
	}
	l := doclet.Listing{Pages: []doclet.Summary{{ID: all[i].ID}}}
	if i+1 < len(all) {
		l.After = all[i].ID
	}
	return l, nil
}

func (f fakePages) Get(_ context.Context, ref string, _ statelog.Freshness) (doclet.Detail, error) {
	for _, pages := range f.pages {
		for _, p := range pages {
			if p.ID == ref {
				return doclet.Detail{Page: p}, nil
			}
		}
	}
	return doclet.Detail{}, doclet.ErrNotFound
}

type fakeFiles struct{ pages [][]worklet.File }

func (f fakeFiles) EveryFile(_ context.Context, after worklet.FileCursor, _ statelog.Freshness) (
	[]worklet.File, worklet.FileCursor, error) {
	i := 0
	if after != (worklet.FileCursor{}) {
		for i < len(f.pages) && (f.pages[i][len(f.pages[i])-1].Path != after.Path) {
			i++
		}
		i++
	}
	if i >= len(f.pages) {
		return nil, worklet.FileCursor{}, nil
	}
	last := f.pages[i][len(f.pages[i])-1]
	return f.pages[i], worklet.FileCursor{Project: last.Project, Path: last.Path}, nil
}

// entries collects what s emits, each opened and read whole.
func entries(t *testing.T, s Section) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := s.Entries(t.Context(), func(e Entry) error {
		rc, err := e.Open(t.Context())
		if err != nil {
			return err
		}
		defer func() { _ = rc.Close() }()
		b, err := io.ReadAll(rc)
		out[e.Path] = string(b)
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", s.Name(), err)
	}
	return out
}

// EVERY LIVE PAGE OF EVERY CONTAINER IS EXPORTED, page after page of the
// listing, and a trashed page is not.
func TestEveryLivePageIsExported(t *testing.T) {
	t.Parallel()
	trashed := time.Now()
	got := entries(t, PagesSection(fakePages{pages: map[string][]doclet.Page{
		"ENG": {{ID: "p1", Title: "Runbook", Body: "Restart it."}, {ID: "p2", Title: "Old", TrashedAt: &trashed},
			{ID: "p3", Title: "Onboarding", Body: "Read this."}},
	}}))
	if len(got) != 2 || !strings.HasPrefix(got["ENG/p1.md"], "# Runbook\n\nRestart it.") || got["ENG/p3.md"] == "" {
		t.Errorf("the pages exported are %v", got)
	}
}

// EVERY FILE IS EXPORTED FROM THE STORE, every page of the walk, its bytes
// checked against its row.
func TestEveryFileIsExportedFromTheStore(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	put := func(project, path, content string) worklet.File {
		o, err := r.store.Put(t.Context(), strings.NewReader(content), 1<<20, objstore.PutMeta{})
		if err != nil {
			t.Fatal(err)
		}
		return worklet.File{Project: project, Path: path, Hash: o.Hash, Size: o.Size, Object: o.Key}
	}
	got := entries(t, FilesSection(fakeFiles{pages: [][]worklet.File{
		{put("WEB", "index.md", "home"), put("WEB", "docs/a.md", "a")},
		{put("OPS", "plan.md", "the plan")},
	}}, r.store))
	if len(got) != 3 || got["WEB/index.md"] != "home" || got["OPS/plan.md"] != "the plan" {
		t.Errorf("the files exported are %v", got)
	}
}
