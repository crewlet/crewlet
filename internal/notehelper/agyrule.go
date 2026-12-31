package main

import (
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/claudesettings"
)

// agyRule is what Antigravity CLI 1.5.30 loads of an `.agents/rules` file at
// a session's start, and whether it loads it (measured on the linux-x64
// tarball, SHA-256 716f4af3…6060): only a file whose frontmatter, read as
// YAML, sets `trigger` (case-exact) to `always_on`, quoted or not, trailing
// spaces and CRLF line ends alike; a file with no frontmatter, another
// trigger (`model_decision`, `glob`), `Trigger` or `trigger:always_on` loads
// nothing. What loads is the body after the frontmatter, as written.
func agyRule(raw []byte, _ *treeScope) ([]byte, bool) {
	front, ok := claudesettings.Frontmatter(raw)
	if !ok {
		return nil, false
	}
	var keys struct {
		Trigger string `yaml:"trigger"`
	}
	text := strings.TrimPrefix(string(raw), "\uFEFF")
	if yaml.Unmarshal([]byte(strings.ReplaceAll(strings.Join(front, "\n"), "\r", "")), &keys) != nil ||
		keys.Trigger != "always_on" {
		return nil, false
	}
	// THE BODY starts after the closing line, the opening and the front's
	// lines each ending in a newline.
	at := 0
	for range len(front) + 2 {
		next := strings.IndexByte(text[at:], '\n')
		if next < 0 {
			return nil, true
		}
		at += next + 1
	}
	return []byte(text[at:]), true
}
