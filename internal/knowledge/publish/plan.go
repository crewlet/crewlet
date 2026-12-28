package publish

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/knowledge"
)

// File is one file of a directory, and the page it is.
type File struct {
	Path string
	Page Page

	// Skill is the key of the tool skill that it holds, in small letters, and empty for any
	// other page.
	Skill string
}

// ErrSkillsOff is a tool skill in the directory of a company that has no space for them.
var ErrSkillsOff = errors.New("it is a tool skill, and this company has them turned off: knowledge.skills_container is empty")

// Read is what the files under root are, each page before those that go under it.
//
// THE FILE SAYS WHAT IT IS, not its folder: one whose head has a `trigger` is a tool skill
// and goes to the space skillsSpace. Under another folder's space it would be an instruction
// for one moment that every agent's search finds.
func Read(root, skillsSpace string) ([]File, error) {
	paths, err := knowledge.CollectMarkdown(root)
	if err != nil {
		return nil, err
	}
	files := make([]File, 0, len(paths))
	seen := map[string]string{}
	for _, path := range paths {
		f, err := read(path, skillsSpace)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		at := place(f.Page.Space, f.Page.Title)
		if other, taken := seen[at]; taken {
			// THE SECOND WOULD WRITE OVER THE FIRST at every run.
			return nil, fmt.Errorf("%s and %s are both the page %q in %s: give one of them another title",
				other, path, f.Page.Title, f.Page.Space)
		}
		seen[at] = path
		files = append(files, f)
	}
	return parentsFirst(files)
}

// Spaces are the keys of those that the files go to, in order.
func Spaces(files []File) []string {
	keys := map[string]bool{}
	for _, f := range files {
		keys[f.Page.Space] = true
	}
	return slices.Sorted(maps.Keys(keys))
}

// place is a page's in the company's wiki. A `parent` that somebody typed has not always the
// case of the heading it means.
func place(space, title string) string {
	return strings.ToUpper(strings.TrimSpace(space)) + "\x00" + strings.ToLower(strings.TrimSpace(title))
}

func read(path, skillsSpace string) (File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	f := File{Path: path}
	if skills.IsSkill(string(raw)) {
		f, err = skillFile(path, string(raw), skillsSpace)
	} else {
		var doc knowledge.Doc
		doc, err = knowledge.ParseDoc(path)
		f.Page = Page{Space: strings.ToUpper(doc.Container), Title: doc.Title, Text: doc.Markdown, Parent: doc.Parent, Labels: doc.Labels}
	}
	switch {
	case err != nil:
		return File{}, err
	case f.Page.Space == "" || f.Page.Space == ".":
		return File{}, errors.New("it is in no space: put it in a folder named by the key of one, or name it with `space:` in its head")
	}
	return f, f.Page.Valid()
}

// skillFile is a tool skill as a page: its head in a code block, since a wiki makes a line of
// its own out of a `---` ([skills.FromMarkdown] reads both).
func skillFile(path, raw, space string) (File, error) {
	if space = strings.ToUpper(strings.TrimSpace(space)); space == "" {
		return File{}, ErrSkillsOff
	}
	skill, err := skills.Parse(raw, skills.Source{})
	if err != nil {
		return File{}, err
	}
	head := strings.TrimSpace(knowledge.FrontmatterPattern.FindStringSubmatch(raw)[1])
	fence := "```"
	for strings.Contains(head, fence) {
		fence += "`"
	}
	return File{Path: path, Skill: skillKey(skill.Key), Page: Page{
		Space: space, Title: cmp.Or(skill.Title, skill.Key), Labels: []string{SkillLabel},
		Text: fence + "yaml\n" + head + "\n" + fence + "\n\n" + skill.Body,
	}}, nil
}

// parentsFirst puts every page after the one it names as its parent, which has to be there
// by then: the one of its title is looked for, and a second pass would write everything
// twice. Pages that are under each other are refused, or some of them would stand at the top.
func parentsFirst(files []File) ([]File, error) {
	at := make(map[string]int, len(files))
	for i, f := range files {
		at[place(f.Page.Space, f.Page.Title)] = i
	}
	const (
		waiting = iota
		entered
		done
	)
	state, out := make([]int, len(files)), make([]File, 0, len(files))
	var visit func(i int, above []string) error
	visit = func(i int, above []string) error {
		above = append(above, files[i].Path)
		switch state[i] {
		case done:
			return nil
		case entered:
			return fmt.Errorf("these pages are each under the next: %s. One of them needs another `parent:`, or none",
				strings.Join(above, " -> "))
		}
		state[i] = entered
		if parent := files[i].Page.Parent; parent != "" {
			if j, here := at[place(files[i].Page.Space, parent)]; here {
				if err := visit(j, above); err != nil {
					return err
				}
			}
		}
		state[i] = done
		out = append(out, files[i])
		return nil
	}
	for i := range files {
		if err := visit(i, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}
