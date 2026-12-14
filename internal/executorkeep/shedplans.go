package executorkeep

import (
	"fmt"
	"strings"
)

// ShedPlans is what a session's pack left out of its plans and task lists to
// keep it within the bound a kept session is held to: after its record's
// lines were cut, the plan files it shed, largest first, as the box counted
// them (ADR-0073's amendment "a session's plans and task lists travel with
// it"). A plan is worth less than its conversation, so a runaway plan write
// costs the plan, never the session. The first [ShedPlansMaxNamed] are named;
// More and MoreBytes count the rest. Nil where nothing was shed.
type ShedPlans struct {
	Files     []ShedPlan `json:"files,omitempty"`
	More      int64      `json:"more,omitempty"`
	MoreBytes int64      `json:"more_bytes,omitempty"`
}

// ShedPlan is one plan file a pack shed: its path in the archive, under the
// harness's plan root, and its size.
//
// NO UNTRUSTED TAG: a path is held to the plan store's own pattern by its
// reader and to [ShedPathWithin]'s characters here, which spell no words.
type ShedPlan struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// ShedPlansMaxNamed is how many shed plan files a capture names. EIGHT: a
// runaway write is one file or a few, and a list past eight is read as its
// count; it keeps the record's share of it under 2 KiB ([ShedPathMaxBytes]).
const ShedPlansMaxNamed = 8

// ShedPathMaxBytes bounds a shed plan file's path: a plan root's directory, a
// session id ([TurnIDMaxBytes] covers every harness's) and a file name.
const ShedPathMaxBytes = 192

// ShedPathWithin reports whether p is a path a pack names a shed plan file by:
// 1 to [ShedPathMaxBytes] bytes of letters, digits, `.`, `_`, `-` and `/`,
// relative, every segment present and none `.` or `..`.
func ShedPathWithin(p string) bool {
	if p == "" || len(p) > ShedPathMaxBytes {
		return false
	}
	for _, r := range p {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-',
			r == '/':
		default:
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// Within reports whether s is a shed a record holds: at least one file, at
// most [ShedPlansMaxNamed] named, each path within [ShedPathWithin] and none
// twice, every size above zero, and a count of the rest only beside a full
// list, with its bytes.
func (s ShedPlans) Within() bool {
	if len(s.Files) == 0 || len(s.Files) > ShedPlansMaxNamed || s.More < 0 || s.MoreBytes < 0 ||
		(s.More > 0) != (s.MoreBytes > 0) || (s.More > 0 && len(s.Files) < ShedPlansMaxNamed) {
		return false
	}
	seen := make(map[string]bool, len(s.Files))
	for _, f := range s.Files {
		if !ShedPathWithin(f.Path) || f.Bytes <= 0 || seen[f.Path] {
			return false
		}
		seen[f.Path] = true
	}
	return true
}

// Sentence is the shed in the engine's words, the one sentence every surface
// that shows a kept session says of it: each file named with its size, then
// how many more and their bytes.
func (s ShedPlans) Sentence() string {
	named := make([]string, len(s.Files))
	for i, f := range s.Files {
		named[i] = fmt.Sprintf("%s (%d bytes)", f.Path, f.Bytes)
	}
	list := strings.Join(named, ", ")
	if s.More > 0 {
		list += fmt.Sprintf(", and %d more files (%d bytes)", s.More, s.MoreBytes)
	}
	return "Plan files were left out of this session to keep it within the bound a kept session is held to, " +
		"largest first, after its transcript was cut: " + list + "."
}
