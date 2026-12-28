package publish_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
)

// shelf is a wiki that keeps what is written: a run is reads and writes that have to agree,
// so one that gave canned answers would let a second run make a page again.
type shelf struct {
	pages []*sheet

	// refuse are the titles that can't be written, unlabelled those of the labels that don't
	// stick, and unread fails every list.
	refuse, unlabelled []string
	unread             error

	// asked are the titles of every question, and deleted the ids of the pages taken away.
	asked   [][]string
	deleted []string
}

type sheet struct {
	id, space, title, text, under string
	version                       int
	labels                        []string
}

func (s *shelf) Lacking(_ context.Context, spaces []string) ([]string, error) { return nil, nil }

func (s *shelf) Titled(_ context.Context, space string, titles ...string) ([]publish.Listed, error) {
	if s.unread != nil {
		return nil, s.unread
	}
	s.asked = append(s.asked, titles)
	var out []publish.Listed
	for _, p := range s.pages {
		if p.space == space && slices.ContainsFunc(titles, func(t string) bool { return strings.EqualFold(t, p.title) }) {
			out = append(out, publish.Listed{ID: p.id, Title: p.title, Version: fmt.Sprint(p.version)})
		}
	}
	return out, nil
}

func (s *shelf) Labelled(_ context.Context, space, label string) ([]skills.Page, error) {
	if s.unread != nil {
		return nil, s.unread
	}
	var out []skills.Page
	for _, p := range s.pages {
		if p.space == space && slices.Contains(p.labels, label) {
			out = append(out, skills.Page{ID: p.id, Title: p.title, Text: skills.FromMarkdown(p.text)})
		}
	}
	return out, nil
}

func (s *shelf) Write(_ context.Context, d publish.Draft) (publish.Written, error) {
	if slices.Contains(s.refuse, d.Title) {
		return publish.Written{}, errors.New("the page is locked")
	}
	page := s.page(d.ID)
	if d.ID == "" {
		page = &sheet{id: fmt.Sprintf("p%d", len(s.pages)+1), space: d.Space, under: d.Under}
		s.pages = append(s.pages, page)
	} else if d.Version != fmt.Sprint(page.version) {
		return publish.Written{}, publish.ErrMoved
	}
	page.title, page.text = d.Title, d.Text
	page.version++
	out := publish.Written{ID: page.id, URL: "https://wiki.example.com/" + page.id}
	for _, label := range d.Labels {
		if !slices.Contains(s.unlabelled, label) {
			page.labels = append(page.labels, label)
			out.Labels = append(out.Labels, strings.ToUpper(label))
		}
	}
	return out, nil
}

func (s *shelf) Delete(_ context.Context, id string) error {
	s.deleted = append(s.deleted, id)
	s.pages = slices.DeleteFunc(s.pages, func(p *sheet) bool { return p.id == id })
	return nil
}

func (s *shelf) page(id string) *sheet {
	for _, p := range s.pages {
		if p.id == id {
			return p
		}
	}
	return nil
}

func (s *shelf) called(t *testing.T, title string) *sheet {
	t.Helper()
	for _, p := range s.pages {
		if p.title == title {
			return p
		}
	}
	t.Fatalf("there is no page %q", title)
	return nil
}

// put is what a node does with each page of a run.
func (s *shelf) put(ctx context.Context, p publish.Page) (publish.Outcome, string, error) {
	out, err := publish.Put(ctx, s, p)
	why := ""
	if err != nil {
		why = err.Error()
	}
	return out, why, nil
}

func run(t *testing.T, s *shelf, files []publish.File) publish.Report {
	t.Helper()
	report, err := publish.Publish(t.Context(), files, s.put)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func read(t *testing.T, files map[string]string) []publish.File {
	t.Helper()
	out, err := publish.Read(folder(t, files), "TS")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func skillText(key, title string) string {
	return "---\nkey: " + key + "\ntitle: " + title + "\nsummary: How this company does it.\nphases: [execute]\ntrigger:\n  mcp_server: gitlab\n---\n\n# " + title + "\n\n- Tag the release.\n"
}

// A head with a fence of its own is still one block, which ends where the head does.
func TestAToolSkillsHeadIsOneBlockWhateverIsInIt(t *testing.T) {
	t.Parallel()
	text := strings.Replace(skillText("Deploy", "Deploying"), "summary: How this company does it.\n", "summary: |\n  Run\n  ```\n  make deploy\n  ```\n", 1)
	files := read(t, map[string]string{"eng/deploy.md": text})
	skill, err := skills.Parse(skills.FromMarkdown(files[0].Page.Text), skills.Source{})
	if err != nil || skill.Summary != "Run\n```\nmake deploy\n```" || !strings.Contains(skill.Body, "Tag the release.") {
		t.Errorf("the page reads back as %+v, %v:\n%s", skill, err, files[0].Page.Text)
	}
}

// A FILE GOES WHERE IT SAYS, not where it lies: a tool skill in another folder's space would
// be an instruction for one moment that every agent's search finds.
func TestAToolSkillGoesToTheSpaceOfTheSkillsWhereverItLies(t *testing.T) {
	t.Parallel()
	files := read(t, map[string]string{
		"eng/deploy.md":     skillText("Deploy", "Deploying"),
		"eng/onboarding.md": "# Onboarding\n\nHi.\n",
	})
	if got := publish.Spaces(files); !slices.Equal(got, []string{"ENG", "TS"}) {
		t.Fatalf("the files go to %v", got)
	}
	for _, f := range files {
		switch f.Page.Title {
		case "Deploying":
			if f.Page.Space != "TS" || f.Skill != "deploy" || !slices.Equal(f.Page.Labels, []string{publish.SkillLabel}) {
				t.Errorf("the skill is %+v", f)
			}
			if !strings.HasPrefix(f.Page.Text, "```yaml\nkey: Deploy\n") {
				t.Errorf("a wiki would take the skill's head apart: %q", f.Page.Text)
			}
			if skill, err := skills.Parse(skills.FromMarkdown(f.Page.Text), skills.Source{}); err != nil || skill.Key != "Deploy" ||
				!strings.Contains(skill.Body, "Tag the release.") {
				t.Errorf("the page reads back as %+v, %v", skill, err)
			}
		case "Onboarding":
			if f.Page.Space != "ENG" || f.Skill != "" || len(f.Page.Labels) != 0 {
				t.Errorf("the page is %+v", f)
			}
		}
	}
}

// A folder is refused WHOLE, before a page of it is written, for what no app has to be asked.
func TestAFolderThatCantBePublishedWholeIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files  map[string]string
		skills string
		want   string
	}{
		"two files are one page": {
			files: map[string]string{"ENG/a.md": "# Deploying\n", "ENG/b.md": "# deploying\n"}, skills: "TS", want: "are both the page",
		},
		"two pages are under each other": {
			files: map[string]string{
				"ENG/a.md": "---\nparent: B\n---\n\n# A\n", "ENG/b.md": "---\nparent: A\n---\n\n# B\n",
			}, skills: "TS", want: "each under the next",
		},
		"a skill where the company has them off": {
			files: map[string]string{"ENG/a.md": skillText("deploy", "Deploying")}, want: publish.ErrSkillsOff.Error(),
		},
		"a page that is too long": {
			files: map[string]string{"ENG/a.md": "# A\n\n" + strings.Repeat("a", publish.MaxText+1)}, skills: "TS", want: "bytes",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := publish.Read(folder(t, tc.files), tc.skills); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the folder was read with %v, want %q", err, tc.want)
			}
		})
	}
}

// A file that lies in no folder is in no space, and one that names its space needs no folder.
func TestAFileBesideTheFoldersNamesItsSpace(t *testing.T) {
	t.Chdir(folder(t, map[string]string{"a.md": "# A\n"}))
	if _, err := publish.Read(".", "TS"); err == nil || !strings.Contains(err.Error(), "it is in no space") {
		t.Errorf("the file was read with %v", err)
	}
	t.Chdir(folder(t, map[string]string{"a.md": "---\nspace: eng\n---\n\n# A\n"}))
	if files, err := publish.Read(".", "TS"); err != nil || !slices.Equal(publish.Spaces(files), []string{"ENG"}) {
		t.Errorf("the file was read as %+v, %v", files, err)
	}
}

// A SECOND RUN CHANGES the pages that the first one made, and makes none again.
func TestASecondRunChangesThePagesOfTheFirst(t *testing.T) {
	t.Parallel()
	s := &shelf{}
	first := run(t, s, read(t, map[string]string{"ENG/a.md": "# Deploying\n\nOld.\n"}))
	second := run(t, s, read(t, map[string]string{"ENG/a.md": "# DEPLOYING\n\nNew.\n"}))
	if len(first.Created) != 1 || len(second.Updated) != 1 || len(second.Created) != 0 || len(s.pages) != 1 {
		t.Fatalf("made %+v, then %+v: %d pages", first, second, len(s.pages))
	}
	if !strings.Contains(s.pages[0].text, "New.") {
		t.Errorf("the page still says %q", s.pages[0].text)
	}
	if want := "ENG/Deploying  https://wiki.example.com/p1"; first.Created[0] != want {
		t.Errorf("the page is reported as %q, want %q", first.Created[0], want)
	}
}

// A new page goes under its parent, also where the same run wrote that one: its id is then
// known, and an app may find it by its title only later. WHERE A PAGE STANDS IS UP TO PEOPLE
// after that.
func TestANewPageGoesUnderItsParentAndIsNeverMoved(t *testing.T) {
	t.Parallel()
	s := &shelf{}
	files := map[string]string{
		"ENG/a-child.md": "---\nparent: runbooks\n---\n\n# Child\n",
		"ENG/z-top.md":   "# Runbooks\n",
	}
	run(t, s, read(t, files))
	child, top := s.called(t, "Child"), s.called(t, "Runbooks")
	if child.under != top.id {
		t.Fatalf("the page is under %q, not %q", child.under, top.id)
	}
	for _, titles := range s.asked {
		if len(titles) != 1 {
			t.Errorf("asked for %v: the parent was written a moment ago, and its id is known", titles)
		}
	}
	child.under = ""
	if report := run(t, s, read(t, files)); child.under != "" || len(report.Notes) != 0 {
		t.Errorf("a page that somebody moved went back under %q (%v)", child.under, report.Notes)
	}
	delete(files, "ENG/z-top.md")
	files["ENG/late.md"] = "---\nparent: RUNBOOKS\n---\n\n# Late\n"
	run(t, s, read(t, files))
	if late := s.called(t, "Late"); late.under != top.id {
		t.Errorf("a page whose parent is there already is under %q", late.under)
	}
}

// A page whose parent isn't there is written all the same, and said.
func TestAPageWithoutItsParentStandsAtTheTopAndIsSaid(t *testing.T) {
	t.Parallel()
	for name, there := range map[string][]*sheet{
		"none":     nil,
		"two such": {{id: "x", space: "ENG", title: "Runbooks"}, {id: "y", space: "ENG", title: "runbooks"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &shelf{pages: there}
			report := run(t, s, read(t, map[string]string{"ENG/a.md": "---\nparent: Runbooks\n---\n\n# Child\n"}))
			if len(report.Created) != 1 || s.called(t, "Child").under != "" || len(report.Notes) != 1 ||
				!strings.Contains(report.Notes[0], "stands at the top of ENG") {
				t.Errorf("report = %+v", report)
			}
		})
	}
}

// ONE PAGE THAT CAN'T BE WRITTEN COSTS NO OTHER, and one whose title the space has twice is
// not guessed at.
func TestAPageThatFailsLeavesTheRestToBeWritten(t *testing.T) {
	t.Parallel()
	s := &shelf{refuse: []string{"Locked"}, pages: []*sheet{
		{id: "x", space: "ENG", title: "Twice", text: "Mine."}, {id: "y", space: "ENG", title: "twice", text: "Mine."},
	}}
	report := run(t, s, read(t, map[string]string{"ENG/a.md": "# Locked\n", "ENG/b.md": "# Twice\n", "ENG/c.md": "# Open\n"}))
	if len(report.Created) != 1 || len(report.Failed) != 2 {
		t.Fatalf("report = %+v", report)
	}
	if !strings.Contains(report.Failed[0], "ENG/Locked: the page is locked") || !strings.Contains(report.Failed[1], publish.ErrTwice.Error()) {
		t.Errorf("failed: %v", report.Failed)
	}
	if s.page("x").text != "Mine." || s.page("y").text != "Mine." {
		t.Error("one of two pages with the title was written over")
	}
}

// An error that is no page's own ends the run, with what was written by then.
func TestARunEndsWhereNoPageCanBeWritten(t *testing.T) {
	t.Parallel()
	s, asked := &shelf{}, 0
	down := errors.New("the node is down")
	report, err := publish.Publish(t.Context(), read(t, map[string]string{"ENG/a.md": "# A\n", "ENG/b.md": "# B\n", "ENG/c.md": "# C\n"}),
		func(ctx context.Context, p publish.Page) (publish.Outcome, string, error) {
			if asked++; asked == 2 {
				return publish.Outcome{}, "", down
			}
			return s.put(ctx, p)
		})
	if !errors.Is(err, down) || !strings.Contains(err.Error(), "ENG/B") || asked != 2 || len(report.Created) != 1 {
		t.Errorf("ended after %d with %v: %+v", asked, err, report)
	}
}

// A LABEL THAT DOESN'T STICK IS A NOTE. That of a tool skill has a consequence, which is said.
func TestALabelThatDoesNotStickIsANote(t *testing.T) {
	t.Parallel()
	s := &shelf{unlabelled: []string{publish.SkillLabel, "runbook"}}
	report := run(t, s, read(t, map[string]string{
		"ENG/a.md":  "---\nlabels: [runbook, eng]\n---\n\n# A\n",
		"ENG/ts.md": skillText("deploy", "Deploying"),
	}))
	if len(report.Created) != 2 || len(report.Failed) != 0 || len(report.Notes) != 2 {
		t.Fatalf("report = %+v", report)
	}
	if !strings.Contains(report.Notes[0], `"runbook"`) || strings.Contains(report.Notes[0], "-prune") ||
		!strings.Contains(report.Notes[1], publish.SkillLabel) || !strings.Contains(report.Notes[1], "-prune") {
		t.Errorf("notes: %q", report.Notes)
	}
	if got := s.called(t, "A").labels; !slices.Equal(got, []string{"eng"}) {
		t.Errorf("the page carries %v", got)
	}
}

// ONLY WHAT AN IMPORT WROTE is told to have no file: not a skill that a person wrote, nor a
// page that was made into something else. One that can't be read any more is said, since
// which file it is of nobody can tell, and it stays.
func TestOnlyASkillThatAnImportWroteIsAnOrphan(t *testing.T) {
	t.Parallel()
	mine := []string{publish.SkillLabel}
	s := &shelf{pages: []*sheet{
		{id: "kept", space: "TS", title: "Deploying", text: skillText("DEPLOY", "Deploying"), labels: mine},
		{id: "gone", space: "TS", title: "The old way", text: skillText("retired", "The old way"), labels: mine},
		{id: "theirs", space: "TS", title: "By hand", text: skillText("by-hand", "By hand")},
		{id: "notes", space: "TS", title: "Notes", text: "Just notes.", labels: mine},
		{id: "broken", space: "TS", title: "Broken", text: "---\ntrigger:\n  tool: x\n---\n\nNo key.\n", labels: mine},
	}}
	imported, err := publish.Skills(t.Context(), s, "TS")
	if err != nil {
		t.Fatal(err)
	}
	gone, notes := publish.Orphans(read(t, map[string]string{"TS/deploy.md": skillText("deploy", "Deploying")}), imported)
	if len(gone) != 1 || gone[0].ID != "gone" {
		t.Errorf("without a file are %+v", gone)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], `"Broken"`) {
		t.Errorf("notes = %q", notes)
	}
	s.unread = errors.New("the wiki is down")
	if _, err := publish.Skills(t.Context(), s, "TS"); !errors.Is(err, s.unread) {
		t.Errorf("a list that failed is %v: it would read as no skill at all", err)
	}
}

// A NODE LOOKS AGAIN before it deletes: whoever asks may have looked an hour ago, and what is
// asked for may be no tool skill at all.
func TestOnlyAnImportsOwnSkillIsDeleted(t *testing.T) {
	t.Parallel()
	mine := []string{publish.SkillLabel}
	s := &shelf{pages: []*sheet{
		{id: "gone", space: "TS", title: "The old way", text: skillText("retired", "The old way"), labels: mine},
		{id: "theirs", space: "TS", title: "By hand", text: skillText("by-hand", "By hand")},
		{id: "notes", space: "TS", title: "Notes", text: "Just notes.", labels: mine},
		{id: "broken", space: "TS", title: "Broken", text: "---\ntrigger:\n  tool: x\n---\n\nNo key.\n", labels: mine},
		{id: "elsewhere", space: "ENG", title: "Elsewhere", text: skillText("else", "Elsewhere"), labels: mine},
	}}
	for _, id := range []string{"theirs", "notes", "broken", "elsewhere", "nowhere"} {
		if err := publish.Remove(t.Context(), s, "TS", id); !errors.Is(err, publish.ErrNotOurs) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if len(s.deleted) != 0 {
		t.Fatalf("deleted %v", s.deleted)
	}
	if err := publish.Remove(t.Context(), s, "TS", "gone"); err != nil || !slices.Equal(s.deleted, []string{"gone"}) {
		t.Errorf("deleted %v: %v", s.deleted, err)
	}
}

// A page is checked by the node too: a request need not come from the command.
func TestAPageOverABoundIsRefused(t *testing.T) {
	t.Parallel()
	good := publish.Page{Space: "ENG", Title: "A", Text: "Hi."}
	if err := good.Valid(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*publish.Page){
		"no space": func(p *publish.Page) { p.Space = " " }, "small letters": func(p *publish.Page) { p.Space = "eng" },
		"no title": func(p *publish.Page) { p.Title = " " }, "too long": func(p *publish.Page) { p.Text = strings.Repeat("a", publish.MaxText+1) },
		"too many labels": func(p *publish.Page) { p.Labels = make([]string, publish.MaxLabels+1) },
	} {
		page := good
		change(&page)
		if page.Valid() == nil {
			t.Errorf("%s: the page was taken", name)
		}
	}
}
