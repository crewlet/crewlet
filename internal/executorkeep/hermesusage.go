package executorkeep

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// HermesSkillUsage is Hermes Agent's record of its skills (`skills/.usage.json`
// under its home): one JSON object, a record per skill's name, which says
// whether its curator manages the skill and when it was last used. Hermes
// 0.23.3 writes it as Python's json.dumps(indent=2, sort_keys=True,
// ensure_ascii=False) and reads a file it cannot parse as empty
// (tools/skill_usage.py:380-392 at v0.23.3, read), which would hand every
// skill back to nobody. An entry is one skill's member, keyed by its name, so
// two runs of one seat each land their own skills' records; Join writes the
// separators and the braces itself, so whatever members a merge keeps make one
// object. A file not in that exact layout is one the format does not key
// ([ErrUnsplit]) and merges whole.
var HermesSkillUsage Format = hermesSkillUsage{}

type hermesSkillUsage struct{}

// hermesUsageMember opens a top-level member of the layout: two spaces of
// indent and the key's quote, where a nested line has four or more.
const hermesUsageMember = `  "`

func (hermesSkillUsage) Name() string { return "hermes_skill_usage" }

func (u hermesSkillUsage) Split(content string) ([]Entry, error) {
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
			out = append(out, Entry{Key: key, Text: line})
			continue
		}
		if len(out) == 0 {
			return nil, errors.New("a line before the first member")
		}
		out[len(out)-1].Text += "\n" + line
	}
	if len(out) != len(top) || u.Join(out) != content {
		return nil, errors.New("not json.dumps' indented layout")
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

func (hermesSkillUsage) Refers(string, Entry) (string, bool) { return "", false }
