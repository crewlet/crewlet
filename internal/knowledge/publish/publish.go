// Package publish puts a directory of authored Markdown into the app that is a company's
// knowledge base: `crewlet knowledge import`.
//
// # Two halves
//
// [Read] is the command's: which page every file is, before anything is asked of anybody.
// [Put], [Skills] and [Remove] are a running node's, which has the app's credentials, one
// page at a time. Between them is [Page], as it goes over the wire.
//
// # A page is known by its title
//
// Nothing else that a file says is the same at every run, and an app has no place for an id
// of ours. So a page renamed in the app is published a second time, two files with one title
// are refused, and so is a title that the space has twice already.
//
// # What it leaves alone
//
// A page that is there is changed and never moved: where it stands is up to whoever moved it.
// A space is never made, since a space is where a whole team works from then on. And only a
// tool skill is ever deleted, where it carries [SkillLabel]: the label says that the import
// wrote it, which nothing else on the page does, so one that a person wrote is never touched.
package publish

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/skills"
)

// SkillLabel marks a page of a tool skill that the import wrote.
const SkillLabel = "crewlet-skill"

const (
	// MaxText is how many bytes a page may say, which is what Doclet takes of one.
	MaxText = 512 << 10

	// MaxLabels is how many labels a file may give its page.
	MaxLabels = 20
)

// Wiki is the app that a company's pages are in, as a node writes there with the company's
// own account.
type Wiki interface {
	// Lacking are those of these spaces that the app doesn't have, or doesn't show this
	// account.
	Lacking(ctx context.Context, spaces []string) ([]string, error)

	// Titled are the pages of a space with one of these titles, in any case.
	Titled(ctx context.Context, space string, titles ...string) ([]Listed, error)

	// Labelled are those that carry a label, with what they say: all of them, or an error.
	Labelled(ctx context.Context, space, label string) ([]skills.Page, error)

	// Write makes or changes a page. It is [ErrMoved] where somebody saved it since Version.
	Write(ctx context.Context, d Draft) (Written, error)

	// Delete takes a page away. One that is gone already is no error.
	Delete(ctx context.Context, id string) error
}

// Listed is a page that a space has.
type Listed struct {
	ID      string
	Title   string
	Version string
}

// Draft is what a wiki is to write: the page with ID as it was at Version, or a new one in
// Space where there is none.
type Draft struct {
	ID, Version  string
	Space, Under string
	Title        string

	// Text is Markdown. A tool skill's begins with a code block that holds its head.
	Text string

	// Labels are added to those that the page has.
	Labels []string
}

// Written is a page as the wiki has it now, with those of the draft's labels that it carries.
type Written struct {
	ID, URL string
	Labels  []string
}

// ErrMoved is a page that somebody saved while it was being published: nothing was written.
var ErrMoved = errors.New("somebody saved the page while it was being published, so nothing was written: run the import again")

// ErrTwice is a title that more than one page of the space has, so that none can be told to
// be the file's.
var ErrTwice = errors.New("more than one page has the title, and which of them the file is can't be told: rename all but one")

// Base is a company's knowledge base as a node reaches it.
type Base struct {
	// Backend is what `knowledge.backend` says, and Title what the app is called.
	Backend string
	Title   string

	// Skills is the key of the space that the tool skills are in, empty for none.
	Skills string

	// Wiki is where the pages go, and nil where none can: Closed says why, as a sentence.
	Wiki   Wiki
	Closed string
}

// Page is one page of a directory.
type Page struct {
	// Space is the key of the one it is in, in capital letters.
	Space string `json:"space"`
	Title string `json:"title" untrusted:"name"`
	Text  string `json:"text" untrusted:"fence"`

	// Labels are added to those it has.
	Labels []string `json:"labels,omitempty"`

	// Parent is the title of the page a new one goes under, empty for none, and Under that
	// page's id where the same run wrote it: an app may find it by its title only later.
	Parent string `json:"parent,omitempty" untrusted:"name"`
	Under  string `json:"under,omitempty"`
}

// Valid is what is wrong with a page before any app is asked of it, and nil for nothing.
func (p Page) Valid() error {
	switch {
	case strings.TrimSpace(p.Space) == "" || p.Space != strings.ToUpper(p.Space):
		return errors.New("the page needs the key of its space, in capital letters")
	case strings.TrimSpace(p.Title) == "":
		return errors.New("the page needs a title")
	case len(p.Text) > MaxText:
		return fmt.Errorf("it has %d bytes, and a page may have %d", len(p.Text), MaxText)
	case len(p.Labels) > MaxLabels:
		return fmt.Errorf("it has %d labels, and a page may have %d", len(p.Labels), MaxLabels)
	}
	return nil
}

// Outcome is what became of a page.
type Outcome struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Created bool   `json:"created"`

	// Unlabelled are those of its labels that it does not carry.
	Unlabelled []string `json:"unlabelled"`

	// Orphaned is a new page that stands at the top of its space, since no one page there has
	// the title of its parent.
	Orphaned bool `json:"orphaned"`
}

// Put writes one page: the one of its title, or a new one.
func Put(ctx context.Context, w Wiki, p Page) (Outcome, error) {
	titles := []string{p.Title}
	if p.Parent != "" && p.Under == "" {
		titles = append(titles, p.Parent)
	}
	found, err := w.Titled(ctx, p.Space, titles...)
	if err != nil {
		return Outcome{}, err
	}
	draft := Draft{Space: p.Space, Title: p.Title, Text: p.Text, Labels: p.Labels}
	var out Outcome
	switch there := titled(found, p.Title); len(there) {
	case 0:
		out.Created, draft.Under = true, p.Under
		if len(titles) > 1 {
			if above := titled(found, p.Parent); len(above) == 1 {
				draft.Under = above[0].ID
			} else {
				out.Orphaned = true
			}
		}
	case 1:
		draft.ID, draft.Version = there[0].ID, there[0].Version
	default:
		return Outcome{}, ErrTwice
	}
	written, err := w.Write(ctx, draft)
	if err != nil {
		return Outcome{}, err
	}
	out.ID, out.URL, out.Unlabelled = written.ID, written.URL, []string{}
	for _, label := range p.Labels {
		if !slices.ContainsFunc(written.Labels, func(has string) bool { return strings.EqualFold(has, label) }) {
			out.Unlabelled = append(out.Unlabelled, label)
		}
	}
	return out, nil
}

func titled(all []Listed, title string) []Listed {
	var out []Listed
	for _, p := range all {
		if sameTitle(p.Title, title) {
			out = append(out, p)
		}
	}
	return out
}

func sameTitle(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// Skill is a page of a tool skill that an import wrote.
type Skill struct {
	ID    string `json:"id"`
	Title string `json:"title" untrusted:"name"`

	// Key is the skill's, in small letters, and empty where the page can't be read as one any
	// more: Problem then says why.
	Key     string `json:"key"`
	Problem string `json:"problem"`
}

// Skills are the pages of tool skills in space that an import wrote. A page that was made
// into something else since is none.
func Skills(ctx context.Context, w Wiki, space string) ([]Skill, error) {
	pages, err := w.Labelled(ctx, space, SkillLabel)
	if err != nil {
		return nil, err
	}
	out := make([]Skill, 0, len(pages))
	for _, page := range pages {
		one := Skill{ID: page.ID, Title: page.Title}
		switch skill, err := skills.Parse(page.Text, skills.Source{}); {
		case page.TooLong:
			one.Problem = "it is longer than a skill may be"
		case !skills.IsSkill(page.Text):
			continue
		case err != nil:
			one.Problem = err.Error()
		default:
			one.Key = skillKey(skill.Key)
		}
		out = append(out, one)
	}
	return out, nil
}

func skillKey(key string) string { return strings.ToLower(strings.TrimSpace(key)) }

// ErrNotOurs is a page that is no tool skill of an import's, so it is not deleted.
var ErrNotOurs = errors.New("the page is no tool skill that an import wrote, or can't be read as one any more, so it was left alone")

// Remove deletes the page of a tool skill in space. IT LOOKS AGAIN, whoever asks: somebody
// may have made the page their own since it was listed.
func Remove(ctx context.Context, w Wiki, space, id string) error {
	all, err := Skills(ctx, w, space)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(s Skill) bool { return s.ID == id && s.Key != "" }) {
		return ErrNotOurs
	}
	return w.Delete(ctx, id)
}
