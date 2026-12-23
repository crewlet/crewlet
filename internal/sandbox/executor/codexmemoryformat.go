package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// codexMemoryChoice is what Codex's settings, every layer of them merged by
// Codex itself ([codexGuard]), say of the format it keeps its memory in.
type codexMemoryChoice struct {
	// read is whether every layer was read: one that was not may choose.
	read bool
	// version is `memories.version`, "" where nobody sets it, and dual
	// `memories.dual_write`, nil likewise. odd is an answer that is neither.
	version string
	dual    *bool
	odd     bool
}

// codexMemoryKeys are the settings that choose the format.
const (
	codexMemoryVersionKey = "version"
	codexMemoryDualKey    = "dual_write"
)

// codexMemoryKey is key of a layer's or the settled `memories` table, nil where
// it holds none.
func codexMemoryKey(table json.RawMessage, key string) json.RawMessage {
	var keys map[string]json.RawMessage
	if json.Unmarshal(table, &keys) != nil || string(keys[key]) == "null" {
		return nil
	}
	return keys[key]
}

// memoryChoice is r's.
func (r codexConfigRead) memoryChoice() codexMemoryChoice {
	if r.Result == nil {
		return codexMemoryChoice{}
	}
	out, table := codexMemoryChoice{read: true}, r.Result.Config.Memories
	if raw := codexMemoryKey(table, codexMemoryVersionKey); raw != nil {
		out.odd = json.Unmarshal(raw, &out.version) != nil || (out.version != "v1" && out.version != "v2")
	}
	if raw := codexMemoryKey(table, codexMemoryDualKey); raw != nil {
		out.odd = json.Unmarshal(raw, &out.dual) != nil || out.odd
	}
	return out
}

// codexFirstFormat is whether a box's Codex keeps its memory in its first
// format, in `memories/`, and why the launch cannot tell, "" where it can.
type codexFirstFormat struct {
	Used   bool   `json:"used"`
	Untold string `json:"untold,omitempty"`
}

// first is c's answer in a home that holds `memories/` or not, AS CODEX 0.180.0
// DECIDES (core/src/config/mod.rs): the version set; with none, the first where
// `dual_write` is set false or the directory is there. A LAUNCH THAT CANNOT
// TELL SAYS NOT USED: a restored `memories/` would itself choose the format
// from then on, where a memory left in the store loses nothing.
func (c codexMemoryChoice) first(holds bool) codexFirstFormat {
	switch {
	case !c.read:
		return codexFirstFormat{Untold: "not every layer of codex's settings could be read"}
	case c.odd:
		return codexFirstFormat{Untold: "codex's memories.version or memories.dual_write holds a value this build does not know"}
	case c.version != "":
		return codexFirstFormat{Used: c.version == "v1"}
	}
	return codexFirstFormat{Used: holds || (c.dual != nil && !*c.dual)}
}

// CodexFirstMemory is where a launch leaves its [codexFirstFormat], for its
// restore and the run's script.
func (p Paths) CodexFirstMemory() string { return p.WorkDir() + "/codex-first-memory.json" }

// writeCodexFirstMemory decides the format for box and leaves it there, before
// anything of the seat's is restored: the directory asked for is the box's own,
// or one Codex kept its memory in at an earlier run there.
func writeCodexFirstMemory(ctx context.Context, box sandbox.Sandbox, paths Paths, choice codexMemoryChoice) error {
	res, err := box.Exec(ctx, "if [ -e "+shellword.Quote(paths.CodexHome()+"/"+codexFirstMemoryDir)+
		" ]; then echo holds; else echo none; fi", sandbox.ExecOptions{})
	said := strings.TrimSpace(res.Stdout)
	if err == nil && (res.ExitCode != 0 || (said != "holds" && said != "none")) {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return fmt.Errorf("executor: telling which format the box's Codex keeps its memory in: %w", err)
	}
	if err = writeJSON(ctx, box, paths.CodexFirstMemory(), choice.first(said == "holds")); err != nil {
		return fmt.Errorf("executor: writing which format the box's Codex keeps its memory in: %w", err)
	}
	return nil
}

// codexFirstUsed is [memoryStore.Uses] for Codex. No record is a launch that
// did not decide, so not used.
func codexFirstUsed(ctx context.Context, box sandbox.Sandbox, paths Paths) (bool, string, error) {
	raw, err := readIfAny(ctx, box, paths, paths.CodexFirstMemory())
	if err != nil {
		return false, "", fmt.Errorf("executor: reading which format the box's Codex keeps its memory in: %w", err)
	}
	var said codexFirstFormat
	if json.Unmarshal(raw, &said) != nil {
		return false, "the launch left no record of it", nil
	}
	return said.Used, said.Untold, nil
}
