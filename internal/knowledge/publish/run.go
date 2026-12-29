package publish

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Report is what became of a folder.
type Report struct {
	// Created and Updated are the pages that were written, each by its space and title, and
	// with its address where the app says one.
	Created, Updated []string

	// Failed are those that were not, each with why.
	Failed []string

	// Notes are what somebody may want to put right on a page that was written.
	Notes []string
}

// Publish hands put each file's page in turn. A page that put says a problem of is reported,
// and the others are written: one that is locked must not cost the rest. An error of put's
// ends the run, and the report has what was written by then.
func Publish(ctx context.Context, files []File, put func(context.Context, Page) (done Outcome, problem string, err error)) (Report, error) {
	var out Report
	ids := map[string]string{} // of the pages that this run wrote
	for _, f := range files {
		page := f.Page
		if page.Parent != "" {
			page.Under = ids[place(page.Space, page.Parent)]
		}
		name := page.Space + "/" + page.Title
		done, problem, err := put(ctx, page)
		switch {
		case err != nil:
			return out, fmt.Errorf("stopped at %s (%s): %w", name, f.Path, err)
		case problem != "":
			out.Failed = append(out.Failed, name+": "+problem)
			continue
		}
		ids[place(page.Space, page.Title)] = done.ID
		written := name
		if done.URL != "" {
			written += "  " + done.URL
		}
		if done.Created {
			out.Created = append(out.Created, written)
		} else {
			out.Updated = append(out.Updated, written)
		}
		if done.Orphaned {
			out.Notes = append(out.Notes, fmt.Sprintf("%s stands at the top of %s: no page there, or more than one, has the title %q of its `parent:`",
				name, page.Space, page.Parent))
		}
		for _, label := range done.Unlabelled {
			note := fmt.Sprintf("%s does not carry its label %q", name, label)
			if label == SkillLabel {
				note += ", so a later -prune leaves it alone when its file is gone"
			}
			out.Notes = append(out.Notes, note)
		}
	}
	return out, nil
}

// Orphans are the tool skills that an import wrote and no file is any more, and a note for
// each page that can't be read as a skill, whose file nobody can tell.
//
// BY WHAT THE FILES SAY, not by what was written: a page that would not be written this time
// still has its file, and it would be deleted for that.
func Orphans(files []File, imported []Skill) (gone []Skill, notes []string) {
	for _, skill := range imported {
		switch {
		case skill.Key == "":
			notes = append(notes, fmt.Sprintf("%q can't be read as a tool skill, so it was left alone: %s", skill.Title, strings.TrimSpace(skill.Problem)))
		case !slices.ContainsFunc(files, func(f File) bool { return f.Skill == skill.Key }):
			gone = append(gone, skill)
		}
	}
	return gone, notes
}
