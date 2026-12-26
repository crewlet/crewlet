package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// A RUN THAT STARTS IN A CHECKOUT IS HANDED WHAT IT READS IN ANOTHER. Claude Code loads
// the CLAUDE.md files and rules around a file it reads only below the directory it started
// in (measured on 2.1.358): from the workspace that is every checkout, from a checkout it
// is that one. So claude-nested hands the others' on the read of a file: those from the
// checkout's root down to it, a rule scoped to paths where the file matches, each once for
// each agent, since a subagent reads with a context of its own.

// readsDir is the directory under a run's checkout state recording what each agent was
// handed by its reads, a file an agent, a path a line.
const readsDir = "reads"

// hookRead is the file a hook's input says the Read tool read, "" for any other tool's
// firing.
func hookRead(raw []byte) string {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	var tool string
	var input struct {
		Path string `json:"file_path"`
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		var into any = new(json.RawMessage)
		switch key {
		case "tool_name":
			into = &tool
		case "tool_input":
			into = &input
		}
		if dec.Decode(into) != nil && key != "tool_input" {
			return ""
		}
		if tool != "" && tool != "Read" {
			return ""
		}
		if tool != "" && input.Path != "" {
			return input.Path
		}
	}
	return ""
}

// readFile is an instruction file handed by its text: its real path, that text, and
// whether it imports one that is not handed with it ([followedTexts]).
type readFile struct {
	real, text string
	lost       bool
}

// handRead is what agent ("" for the main one) is handed for its read of the file at path:
// one block, "" for nothing new. What it does not have room for in budget is named, so the
// model can read it.
func handRead(c nestedConfig, agent, path string, budget *listingBudget, said *skips) (string, error) {
	name, root, real := readIn(c, path)
	if name == "" {
		return "", nil
	}
	found := readTexts(root, real, c.Reads, slices.Contains(c.launched(), name), said)
	if len(found) == 0 {
		return "", nil
	}
	fresh, err := claimReads(c.State, agent, found)
	if err != nil || len(fresh) == 0 {
		return "", err
	}
	header := "# Instructions of the repository `" + name + "`\n\n" + checkoutHeader(name, filepath.Join(c.Workdir, name)) +
		", which this run did not start in, for the file just read"
	blocks, left := []string{header}, []string(nil)
	room := budget.left - budget.cost(header) - budget.cost(linkedImports)
	imports := false
	for _, f := range fresh {
		if cost := budget.cost(f.text); cost <= room {
			room -= cost
			blocks = append(blocks, f.text)
			imports = imports || f.lost
		} else {
			left = append(left, "- "+f.real)
		}
	}
	if imports {
		blocks = slices.Insert(blocks, 1, linkedImports)
	}
	if len(left) > 0 {
		blocks = append(blocks, "These files hold more of them, too long to show here, so read them:\n\n"+strings.Join(left, "\n"))
	}
	return budget.take(strings.Join(blocks, "\n\n")), nil
}

// launched is the names of the checkouts the launch handed, whose root files and rules
// every agent of the run has.
func (c nestedConfig) launched() []string {
	raw, err := os.ReadFile(filepath.Join(c.State, launchedFile))
	var kept []launched
	if err != nil || json.Unmarshal(raw, &kept) != nil {
		return nil
	}
	names := make([]string, len(kept))
	for i, l := range kept {
		names[i] = l.Name
	}
	return names
}

// readIn is the directory of the workspace the file at path really lies in, by its name,
// its real path and the file's; "" for one in none, or in the checkout the run started
// in, whose files Claude Code loads itself.
func readIn(c nestedConfig, path string) (name, root, real string) {
	if !filepath.IsAbs(path) {
		return "", "", ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", ""
	}
	if start, serr := readBounded(filepath.Join(c.State, startFile), maxConfig); serr == nil && len(start) > 0 {
		if at, aerr := filepath.EvalSymlinks(string(start)); aerr == nil && within(at, real) {
			return "", "", ""
		}
	}
	entries, err := os.ReadDir(c.Workdir)
	if err != nil {
		return "", "", ""
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		at, aerr := filepath.EvalSymlinks(filepath.Join(c.Workdir, e.Name()))
		if aerr == nil && len(at) > len(root) && at != real && within(at, real) {
			name, root = e.Name(), at
		}
	}
	return name, root, real
}

// readTexts is the instruction files a read of the file at real, below root, brings, from
// root down to its directory, by slots; at root itself, where the launch handed them
// (handed), only the rules scoped to paths, which it did not.
func readTexts(root, real string, slots []instructionSlot, handed bool, said *skips) []readFile {
	var found []readFile
	seen := map[string]bool{}
	add := func(path string, info os.FileInfo) {
		file, whole, why := inCheckout(path, root, info)
		if why != "" {
			said.say("the instructions %s are left out: %s", path, why)
			return
		}
		defer func() { _ = file.Close() }()
		texts, why := followedTexts(file, whole, root, seen)
		if why != "" {
			said.say("the instructions %s are left out: %s", path, why)
		}
		found = append(found, texts...)
	}
	for _, dir := range dirsDown(root, filepath.Dir(real)) {
		below := strings.TrimPrefix(real, dir+string(filepath.Separator))
		atRoot := dir == root && handed
		for _, slot := range slots {
			if slot.Tree != nil {
				all := *slot.Tree
				all.Scoped = nil
				for _, f := range treeTexts(dir, all, said) {
					if claudeRuleReads(f.raw, slot.Tree.Scoped, below, atRoot) {
						add(f.path, f.info)
					}
				}
				continue
			}
			for _, name := range slot.Names {
				if info, err := os.Stat(filepath.Join(dir, name)); !atRoot && err == nil && info.Mode().IsRegular() {
					add(filepath.Join(dir, name), info)
					break
				}
			}
		}
	}
	return found
}

// dirsDown is root and each directory below it down to dir.
func dirsDown(root, dir string) []string {
	dirs := []string{root}
	below, err := filepath.Rel(root, dir)
	if err != nil || below == "." || !filepath.IsLocal(below) {
		return dirs
	}
	for _, part := range strings.Split(below, string(filepath.Separator)) {
		dirs = append(dirs, filepath.Join(dirs[len(dirs)-1], part))
	}
	return dirs
}

// claudeRuleReads reports whether a rule file raw is handed for a read of below, a path
// from the directory whose `.claude` holds it: one scoped to paths where a pattern matches,
// any other unless the start had it (handed).
func claudeRuleReads(raw []byte, s *treeScope, below string, handed bool) bool {
	if s == nil {
		return !handed
	}
	patterns, ok := claudeScope(raw, *s)
	if !ok {
		return false
	}
	if !slices.ContainsFunc(patterns, func(p string) bool { return !slices.Contains(s.Whole, p) }) {
		return !handed
	}
	return pathMatches(patterns, below)
}

// pathMatches reports whether the path below matches patterns as a .gitignore's lines do,
// which is how Claude Code matches a rule's: one with a slash inside from the top, any other
// at any depth, one that matches a directory matching all below it, and the last to match
// deciding, a `!` before it taking back. One that is no pattern matches, so that its rule is
// handed rather than lost.
func pathMatches(patterns []string, below string) bool {
	matched := false
	for _, p := range patterns {
		for _, one := range expandBraces(p) {
			not := strings.HasPrefix(one, "!")
			re, err := regexp.Compile(ignoreExpression(strings.TrimPrefix(one, "!")))
			if err != nil || re.MatchString(filepath.ToSlash(below)) {
				matched = !not
			}
		}
	}
	return matched
}

// ignoreExpression is a .gitignore pattern as a regular expression over a path.
func ignoreExpression(p string) string {
	p = strings.TrimPrefix(strings.TrimSuffix(p, "/"), "./")
	var b strings.Builder
	if b.WriteString("^"); !strings.Contains(p, "/") {
		b.WriteString("(?:.*/)?")
	}
	p = strings.TrimPrefix(p, "/")
	for i := 0; i < len(p); {
		switch rest := p[i:]; {
		case strings.HasPrefix(rest, "**/"):
			b.WriteString("(?:.*/)?")
			i += 3
		case strings.HasPrefix(rest, "**"):
			b.WriteString(".*")
			i += 2
		case rest[0] == '*':
			b.WriteString("[^/]*")
			i++
		case rest[0] == '?':
			b.WriteString("[^/]")
			i++
		case rest[0] == '[' && strings.IndexByte(rest, ']') > 1:
			end := strings.IndexByte(rest, ']')
			b.WriteString("[" + strings.Replace(rest[1:end], "!", "^", 1) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(rest[:1]))
			i++
		}
	}
	return b.String() + "(?:/.*)?$"
}

// maxBraces bounds the patterns one with braces stands for.
const maxBraces = 256

// expandBraces is the patterns p stands for, each choice of its `{a,b}` groups in turn; p
// itself where a group is never closed or they are past [maxBraces].
func expandBraces(p string) []string {
	out := []string{p}
	for {
		var next []string
		grew := false
		for _, one := range out {
			open := strings.IndexByte(one, '{')
			end := strings.IndexByte(one[open+1:], '}')
			if open < 0 || end < 0 {
				next = append(next, one)
				continue
			}
			inner := one[open+1 : open+1+end]
			if nested := strings.LastIndexByte(inner, '{'); nested >= 0 { // the innermost first
				open += 1 + nested
				inner = inner[nested+1:]
			}
			for _, choice := range strings.Split(inner, ",") {
				next = append(next, one[:open]+choice+one[open+len(inner)+2:])
			}
			grew = true
		}
		if !grew {
			return out
		}
		if len(next) > maxBraces {
			return []string{p}
		}
		out = next
	}
}

// claimReads is which of found agent was not handed yet, recorded as handed under the
// record's lock, so that of two firings at once only one hands a file.
func claimReads(state, agent string, found []readFile) ([]readFile, error) {
	dir := filepath.Join(state, readsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	record := filepath.Join(dir, readsOf(agent))
	had, err := readNames(record)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var fresh []readFile
	var names []string
	for _, f := range found {
		if !slices.Contains(had, f.real) && !slices.Contains(names, f.real) {
			fresh, names = append(fresh, f), append(names, f.real)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	return fresh, appendLines(record, names)
}

// readsOf is the name of agent's record under [readsDir].
func readsOf(agent string) string {
	if agent == "" {
		return "main"
	}
	sum := sha256.Sum256([]byte(agent))
	return hex.EncodeToString(sum[:])
}
