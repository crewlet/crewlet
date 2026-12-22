package executor

import "strings"

// agySkillName is the name Antigravity CLI 1.5.30 lists a skill by: its
// SKILL.md frontmatter's `name:`, its quotes dropped, else its directory's
// name (measured, testdata/agy/1.5.30/memory). Of two skills of one name it
// lists the one whose directory sorts first, the other not at all.
func agySkillName(content, dir string) string { return frontmatterSkillName(content, dir) }

// frontmatterSkillName is a SKILL.md's frontmatter `name:`, its quotes
// dropped, else dir: the frontmatter opening its first line, CRLF read as LF.
func frontmatterSkillName(content, dir string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return dir
	}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		if v, ok := strings.CutPrefix(line, "name:"); ok {
			if v = strings.Trim(strings.TrimSpace(v), `"'`); v != "" {
				return v
			}
		}
	}
	return dir
}
