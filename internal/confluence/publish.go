package confluence

import (
	"context"
	"net/http"
	"strconv"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
)

// Publisher is the instance as [publish] writes into it, with the org account.
type Publisher struct{ Client *Client }

var _ publish.Wiki = Publisher{}

// Lacking implements [publish.Wiki].
func (p Publisher) Lacking(ctx context.Context, spaces []string) ([]string, error) {
	var out []string
	for _, key := range spaces {
		there, err := p.Client.SpaceExists(ctx, key)
		if err != nil {
			return nil, err
		}
		if !there {
			out = append(out, key)
		}
	}
	return out, nil
}

// Titled implements [publish.Wiki]. Confluence has no two pages of one title in a space.
func (p Publisher) Titled(ctx context.Context, space string, titles ...string) ([]publish.Listed, error) {
	var out []publish.Listed
	for _, title := range titles {
		page, found, err := p.Client.PageByTitle(ctx, space, title)
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, publish.Listed{ID: page.ID, Title: page.Title, Version: strconv.Itoa(page.Version)})
		}
	}
	return out, nil
}

// Labelled implements [publish.Wiki].
func (p Publisher) Labelled(ctx context.Context, space, label string) ([]skills.Page, error) {
	pages, err := p.Client.PagesIn(ctx, space)
	if err != nil {
		return nil, err
	}
	var out []skills.Page
	for _, page := range pages {
		if page.HasLabel(label) {
			out = append(out, skillPageOf(page))
		}
	}
	return out, nil
}

// Write implements [publish.Wiki]. A LABEL THAT WON'T STICK COSTS NO PAGE, which is written
// and right by then: it is missing from the answer.
func (p Publisher) Write(ctx context.Context, d publish.Draft) (publish.Written, error) {
	storage, err := StorageOf(d.Text)
	if err != nil {
		return publish.Written{}, err
	}
	var page Page
	if d.ID == "" {
		page, err = p.Client.CreatePage(ctx, d.Space, d.Title, storage, d.Under)
	} else {
		var version int
		if version, err = strconv.Atoi(d.Version); err != nil {
			return publish.Written{}, err
		}
		page, err = p.Client.UpdatePage(ctx, d.ID, d.Title, storage, version)
		if Status(err) == http.StatusConflict {
			return publish.Written{}, publish.ErrMoved
		}
	}
	if err != nil {
		return publish.Written{}, err
	}
	out := publish.Written{ID: page.ID}
	for _, label := range d.Labels {
		if err := p.Client.AddLabel(ctx, page.ID, label); err != nil {
			log.WarnContext(ctx, "confluence_page_unlabelled", "page", page.ID, "label", label, "error", err)
			continue
		}
		out.Labels = append(out.Labels, label)
	}
	return out, nil
}

// Delete implements [publish.Wiki]. Confluence keeps the page in its space's trash.
func (p Publisher) Delete(ctx context.Context, id string) error {
	if err := p.Client.DeletePage(ctx, id); Status(err) != http.StatusNotFound {
		return err
	}
	return nil
}

// SkillPages reads a space's pages as the registry's own shape.
func SkillPages(ctx context.Context, client *Client, space string) ([]skills.Page, error) {
	pages, err := client.PagesIn(ctx, space)
	if err != nil {
		return nil, err
	}
	out := make([]skills.Page, 0, len(pages))
	for _, page := range pages {
		out = append(out, skillPageOf(page))
	}
	return out, nil
}

// SkillPage reads one page as the registry's own shape, with the space it
// lives in now.
//
// A page that no longer exists (deleted, or in the trash, which the content
// API does not serve by default) fails with the API's own 404, which
// [Status] reports; the caller decides that absent means "drop it".
func SkillPage(ctx context.Context, client *Client, id string) (skills.Page, string, error) {
	page, err := client.PageByID(ctx, id)
	if err != nil {
		return skills.Page{}, "", err
	}
	return skillPageOf(page), page.Space, nil
}

// skillPageOf is one page in the registry's shape, the one conversion a walk
// and a single-page read share.
func skillPageOf(page Page) skills.Page {
	return skills.Page{
		// The VERSION travels with the id. Confluence numbers every edit,
		// and a skill's provenance names the revision the registry holds;
		// dropping it would say that Confluence has no version concept.
		ID: page.ID, Title: page.Title, Version: strconv.Itoa(page.Version),
		// The DECODED text, so the skills package stays the one place that
		// decides what a skill is and this one stays the only place that
		// knows how a page is shaped.
		Text: DecodeSkillPage(page.Body),
	}
}
