package executorkeep

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// HermesSkillUsage is Hermes Agent's record of its skills (`skills/.usage.json`
// under its home): one JSON object, a record per skill's name, which says
// whether its curator manages the skill and when it was last used. Hermes
// 0.23.3 writes it as Python's json.dumps(indent=2, sort_keys=True,
// ensure_ascii=False) and reads a file it cannot parse as empty
// (tools/skill_usage.py:380-392 at v0.23.3, read), which would drop every skill
// out of curation. An entry is one skill's member, keyed by its name, so two
// runs of one seat each land their own skills' records (one skill's record
// merges whole: the later wins); Join writes the separators and the braces
// itself, so whatever members a merge keeps make one object. A file not in that
// exact layout, or naming a skill no entry key spells, is one the format does
// not key ([ErrUnsplit]) and merges whole.
var HermesSkillUsage Format = hermesSkillUsage{}

type hermesSkillUsage struct{}

// hermesUsageMember opens a top-level member of the layout: two spaces of
// indent and the key's quote, where a nested line has four or more.
const hermesUsageMember = `  "`

func (hermesSkillUsage) Name() string { return "hermes_skill_usage" }

func (hermesSkillUsage) Split(content string) ([]Entry, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &top); err != nil || top == nil {
		return nil, errors.New("not one JSON object")
	}
	if content == "{}" {
		return nil, nil
	}
	body, opened := strings.CutPrefix(content, "{\n")
	body, closed := strings.CutSuffix(body, "\n}")
	if !opened || !closed {
		return nil, errors.New("not json.dumps' indented layout")
	}
	var out []Entry
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, hermesUsageMember) {
			if n := len(out); n > 0 {
				prev, ok := strings.CutSuffix(out[n-1].Text, ",")
				if !ok {
					return nil, errors.New("a member not separated from the one before it")
				}
				out[n-1].Text = prev
			}
			var key string
			if err := json.NewDecoder(strings.NewReader(line[2:])).Decode(&key); err != nil {
				return nil, fmt.Errorf("a member whose name is unread: %w", err)
			}
			if !ValidEntryKey(key) || slices.ContainsFunc(out, func(e Entry) bool { return e.Key == key }) {
				return nil, fmt.Errorf("a member named %q, which no entry key spells once", key)
			}
			out = append(out, Entry{Key: key, Text: line})
			continue
		}
		if len(out) == 0 {
			return nil, errors.New("a line before the first member")
		}
		out[len(out)-1].Text += "\n" + line
	}
	// Every line a member opened is the object's own, so a nested line at a
	// member's indent shows as more members than the object holds.
	if len(out) != len(top) {
		return nil, errors.New("a nested line at a member's indent")
	}
	return out, nil
}

// Join is the members as one object, in Hermes's layout.
func (hermesSkillUsage) Join(entries []Entry) string {
	if len(entries) == 0 {
		return "{}"
	}
	texts := make([]string, len(entries))
	for i, e := range entries {
		texts[i] = e.Text
	}
	return "{\n" + strings.Join(texts, ",\n") + "\n}"
}

// SkillName implements [SkillRecords]: Hermes keys a skill's record by the
// name it gives the skill, and its own delete forgets that record
// (tools/skill_manager_tool.py:785 at v0.23.3, read).
func (hermesSkillUsage) SkillName(dir, skill string) string {
	return HermesSkillName(skill, path.Base(dir))
}

// Loads implements [SkillRecords]: Hermes loads a skill under its skills
// directory, the record's own, unless a directory on its way is one its
// scanners skip, such as the curator's .archive/, whose purge keeps the record,
// or a support directory (references/, scripts/) right inside a skill
// (agent/skill_utils.py:28-56, hermes_cli/curator.py:503-512 at v0.23.3, read).
func (hermesSkillUsage) Loads(records, dir string, isSkill func(dir string) bool) bool {
	root := path.Dir(records)
	rel, ok := strings.CutPrefix(dir, root+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		if slices.Contains(hermesUnscannedDirs, part) ||
			slices.Contains(hermesSupportDirs, part) && isSkill(path.Join(root, path.Join(parts[:i]...))) {
			return false
		}
	}
	return true
}

// hermesSupportDirs are the directories inside a skill Hermes 0.23.3 reads as
// its parts, never as skills of their own (SKILL_SUPPORT_DIRS,
// agent/skill_utils.py:36, read).
var hermesSupportDirs = []string{"references", "templates", "assets", "scripts"}

// hermesUnscannedDirs are the directories Hermes 0.23.3's skill scanners never
// enter (EXCLUDED_SKILL_DIRS, agent/skill_utils.py:28-32, read).
var hermesUnscannedDirs = []string{".git", ".github", ".hub", ".archive", ".curator_backups", ".locks",
	".hermes-dist", ".venv", "venv", "node_modules", "site-packages", "__pycache__", ".tox", ".nox",
	".pytest_cache", ".mypy_cache", ".ruff_cache"}

// HermesSkillName is the name Hermes 0.23.3 gives a skill whose SKILL.md is
// content: the frontmatter's first non-empty `name:` within its first 4,000
// characters, its quotes stripped, else fallback, the directory's name
// (tools/skill_usage.py:246-257 at v0.23.3, read).
func HermesSkillName(content, fallback string) string {
	if r := []rune(strings.TrimPrefix(content, "\uFEFF")); len(r) > 4000 {
		content = string(r[:4000])
	} else {
		content = string(r)
	}
	lines := strings.Split(content, "\n")
	for i := range lines {
		lines[i] = HermesStrip(lines[i])
	}
	open := slices.Index(lines, "---")
	if open < 0 {
		return fallback
	}
	block := lines[open+1:]
	if end := slices.Index(block, "---"); end >= 0 {
		block = block[:end]
	}
	for _, line := range block {
		if v, ok := strings.CutPrefix(line, "name:"); ok {
			if v = strings.Trim(HermesStrip(v), `"'`); v != "" {
				return v
			}
		}
	}
	return fallback
}
