package executor

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE SEAT'S MEMORY IN A BOX (harnessmemory.go): a launch empties the
// runner's memory scopes before its config is written, lists what the config
// delivered into them, then writes the stored set around those files and
// records both, with each restored file's base, in the box's record of its
// launch. A take at the job's end lists the scopes again and hands back each
// file whose content is not its base, each base file gone (where the listing
// is whole), and names what it cannot take.
//
// THE RECORD IS THE MODEL'S TO REWRITE, as everything in the box is, so the
// launch hands its digest to the run's record ([sandbox.RunHandle.MemoryLaunch])
// and the take hands back the digest of what it read: a take whose record is
// not the launch's applies nothing ([sandbox.MemoryTake]).

// memoryLaunchRecord is where a box keeps the record of what its launch
// restored of the seat's memory.
func (p Paths) memoryLaunchRecord() string { return p.WorkDir() + "/harness-memory-launch.json" }

// memoryListing is where a listing of a box's memory scopes is staged for its
// read ([memoryListCommand]).
func (p Paths) memoryListing() string { return p.WorkDir() + "/harness-memory-listing" }

// memoryOwnerRead is where a file a memory row's owners name is staged for its
// read ([readIfAny]).
func (p Paths) memoryOwnerRead() string { return p.WorkDir() + "/harness-memory-read" }

// memoryLaunch is a box's record of its launch's restore.
type memoryLaunch struct {
	Harness string `json:"harness"`

	// Delivered is each file the launch's config left in a scope, by its
	// digest, empty where the file was past what a listing reads: the
	// launch's, never the seat's ([executorkeep.LeftDelivered]).
	Delivered map[string]string `json:"delivered,omitempty"`

	// Base is each restored file's base, what a take's change is merged
	// against.
	Base map[string]executorkeep.FileBase `json:"base,omitempty"`

	// Installed is each file the run's script installs after the restore
	// ([memoryStore.Installs]), by its digest: the launch's, as is all of
	// its directory.
	Installed map[string]string `json:"installed,omitempty"`

	// Keys is each keyed scope's directory in the box, by its Dir, as the
	// launch resolved it ([memoryScope.Key]); a keyed scope it does not name
	// was neither restored nor is taken.
	Keys map[string]string `json:"keys,omitempty"`

	// Setup is each file the box's setup left in a shared scope, by its path
	// under the box's home, with its digest ([memorySetup]): the setup's,
	// never the seat's. Nil is a setup no listing was read for, whose shared
	// scopes are neither emptied, restored nor taken
	// ([executorkeep.LeftSetupUnknown]); empty is one that left nothing, so
	// it is never omitted.
	Setup map[string]string `json:"setup"`
}

// memorySetup is what box's setup left in row's shared scopes, by path under
// the box's home and digest, as src says to read it: listed in a box made for
// this job, before anything of the seat's runs in it; else carried from the
// record of the job the box was made for, read before the clear removes it
// and only where its digest is the one the engine holds. Nil, the listing
// unknown, where row shares no scope, src is the zero value, that record is
// not the engine's, or the listing is past what a clear lists.
func memorySetup(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	src sandbox.MemorySetup) (map[string]string, error) {
	scopes := sharedListScopes(paths, row)
	switch {
	case !slices.ContainsFunc(row.Scopes, func(s memoryScope) bool { return s.Shared }):
		return nil, nil
	case src.Made:
		read, err := listScopes(ctx, box, paths, row, nil, scopes, memoryListEach(), memoryClearListingMaxBytes)
		if err != nil || !read.complete {
			return nil, err
		}
		out := make(map[string]string, len(read.files)+len(read.tooLarge)+len(read.unread))
		for p, content := range read.files {
			out[row.homeRel(paths, p)] = executorkeep.FileDigest(content)
		}
		for _, p := range slices.Concat(read.tooLarge, read.unread) {
			out[row.homeRel(paths, p)] = ""
		}
		return out, nil
	case src.From == "":
		return nil, nil
	}
	// A RECORD NOT THE ONE THE ENGINE HOLDS carries nothing: what the box's
	// code may have written is never the setup's.
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	if err != nil {
		return nil, fmt.Errorf("reading the box's memory record for its setup listing: %w", err)
	}
	var rec memoryLaunch
	if memoryLaunchDigest(raw) != src.From || json.Unmarshal(raw, &rec) != nil {
		rec = memoryLaunch{}
	}
	return rec.Setup, nil
}

// sharedListScopes is how a listing finds row's shared scopes: never keyed,
// and never one in a checkout, which is the repository's.
func sharedListScopes(paths Paths, row memoryStore) []memoryListScope {
	var out []memoryListScope
	for _, ls := range memoryListScopes(paths, row, nil) {
		if sc, _ := row.scopeOf(paths, ls.stored); sc.Shared && ls.checkout == "" {
			out = append(out, ls)
		}
	}
	return out
}

// homeRel is rel, a path under row's root, as a path under the box's home.
func (row memoryStore) homeRel(paths Paths, rel string) string {
	return strings.TrimPrefix(path.Join(row.Root(paths), rel), paths.Home+"/")
}

// sharedUnknown reports whether p lies in a shared scope of row, in a launch
// whose setup listing is unknown.
func (row memoryStore) sharedUnknown(paths Paths, p string, setup map[string]string) bool {
	scope, in := row.scopeOf(paths, p)
	return in && scope.Shared && setup == nil
}

// memoryListingMaxBytes bounds what a take reads of a listing: the set's
// bound, one file past it so a file the set has no room for is seen as such,
// and 64 KiB of names and sizes for its records. A longer listing is cut, and
// a cut listing infers no removal.
const memoryListingMaxBytes = executorkeep.HarnessSetMaxBytes + executorkeep.HarnessFileMaxBytes + 64<<10

// memoryRead is a box's memory scopes as a listing read them, by stored
// path ([memoryStore.toStored]).
type memoryRead struct {
	files    map[string]string
	tooLarge []string
	unread   []string
	complete bool

	// inCheckout is each scope, stored, that lies in a repository's checkout
	// ([executorkeep.LeftInCheckout]), and otherKeys each directory, in the
	// box, beside a keyed scope's own ([executorkeep.LeftOtherKey]).
	inCheckout []string
	otherKeys  []string
}

// listed is every path the listing named.
func (m memoryRead) listed() map[string]bool {
	out := make(map[string]bool, len(m.files)+len(m.tooLarge)+len(m.unread))
	for p := range m.files {
		out[p] = true
	}
	for _, p := range slices.Concat(m.tooLarge, m.unread) {
		out[p] = true
	}
	return out
}

// without is m less every path drop holds.
func (m memoryRead) without(drop func(string) bool) memoryRead {
	out := m
	out.files = maps.Clone(m.files)
	maps.DeleteFunc(out.files, func(p, _ string) bool { return drop(p) })
	out.tooLarge = slices.DeleteFunc(slices.Clone(m.tooLarge), drop)
	out.unread = slices.DeleteFunc(slices.Clone(m.unread), drop)
	return out
}

// memoryListScope is one scope as a listing finds it: its directory in the
// box under the root, its stored one, what puts it in a checkout
// ([memoryInCheckout]), and a keyed scope's key directory.
type memoryListScope struct {
	dir, stored, checkout, key string
}

// memoryListCommand writes into out a record of every file in scopes under
// root, each as [memoryListEach] names it: only the scopes, since a root may
// be the whole home. A scope in a checkout is `C` and its stored path alone;
// each entry beside a keyed scope's key directory is `S` and its path. Paths
// are NUL-ended; a missing root or scope lists nothing.
func memoryListCommand(root, out string, scopes []memoryListScope, each string) string {
	q := shellword.Quote
	cmd := `LC_ALL=C; export LC_ALL; mkdir -p -- ` + q(path.Dir(out)) + ` && : > ` + q(out) + ` || exit 1; cd -- ` +
		q(root) + ` 2>/dev/null || exit 0`
	for _, s := range scopes {
		list := `if [ -d ` + q(s.dir) + ` ]; then find ` + q(s.dir) + ` ! -type d -exec sh -c ` +
			q(each) + ` _ {} + >> ` + q(out) + ` || exit 1; fi`
		if s.key != "" {
			parent := path.Dir(s.dir)
			list += `; if [ -d ` + q(parent) + ` ]; then find ` + q(parent) + ` -mindepth 1 -maxdepth 1 ! -name ` +
				q(s.key) + ` -exec printf 'S%s\0' {} + >> ` + q(out) + ` || exit 1; fi`
		}
		if s.checkout != "" {
			list = `if ` + s.checkout + `; then printf 'C%s\0' ` + q(s.stored) + ` >> ` + q(out) + `; else ` + list + `; fi`
		}
		cmd += "; " + list
	}
	return cmd
}

// memoryInCheckout is a test that the scope at abs lies in a checkout under
// the box's workspace, a directory between the two holding a `.git`, and ""
// for a scope outside the workspace. Repositories clone to
// `workspace/<repository>`, whose names no memory scope's directory may take
// (TestNoMemoryScopeLiesInACheckout); one cloned there by hand is the
// repository's all the same.
func memoryInCheckout(paths Paths, abs string) string {
	ws := path.Join(paths.Home, sandbox.WorkspaceSubdir)
	if !within(abs, ws) || abs == ws {
		return ""
	}
	var tests []string
	for at := abs; at != ws; at = path.Dir(at) {
		tests = append(tests, `[ -e `+shellword.Quote(at+"/.git")+` ]`)
	}
	slices.Reverse(tests)
	return strings.Join(tests, " || ")
}

// memoryListScopes is how a listing finds row's scopes in a box whose keyed
// scopes keys names; a keyed scope it names no directory for is not looked in.
func memoryListScopes(paths Paths, row memoryStore, keys map[string]string) []memoryListScope {
	var out []memoryListScope
	for _, sc := range row.Scopes {
		dir, ok := sc.inBox(keys)
		if !ok {
			continue
		}
		s := memoryListScope{dir: cmp.Or(dir, "."), stored: sc.stored(),
			checkout: memoryInCheckout(paths, path.Join(row.Root(paths), sc.Dir))}
		if sc.Key != nil {
			s.key = path.Base(dir)
		}
		out = append(out, s)
	}
	return out
}

// memoryListEach is the listing's script over the files it is handed: `F`,
// its path, its size and its bytes for a regular file within the per-file
// bound; `B` and its path for one past it; `L` and its path for a link,
// anything else, never followed, or a file whose size reads as no number.
// The size is held by its digits ([sizePast]), never by the shell's
// arithmetic, which a 32-bit shell wraps past 2 GiB.
func memoryListEach() string {
	limit := int64(executorkeep.HarnessFileMaxBytes)
	return `for f; do if [ -L "$f" ] || [ ! -f "$f" ]; then printf 'L%s\0' "$f"; continue; fi; ` +
		`n=$(wc -c < "$f" | tr -d ' ') || continue; if ` + sizePast("n", limit) + `; then printf 'B%s\0' "$f"; ` +
		`elif ` + sizeWithin("n", limit) + `; then printf 'F%s\0%s\0' "$f" "$n"; head -c "$n" -- "$f"; ` +
		`else printf 'L%s\0' "$f"; fi; done`
}

// memorySkillFile is the file whose directory is a skill (condition 3 of
// #2612), the one file a clear's listing reads, to name its skill.
const memorySkillFile = "SKILL.md"

// memorySkillHeadBytes is what a clear's listing reads of a skill file: the
// 4,000 characters Hermes reads its name within ([hermesSkillName]), each
// at most four bytes in UTF-8.
const memorySkillHeadBytes = 4000 * 4

// memoryClearListingMaxBytes bounds a clear's listing: names, and a head of
// each skill file. 8 MiB holds 100,000 paths of 80 bytes or 500 skills'
// heads, past any skills directory measured (Hermes 0.23.3's whole bundled
// set is 13 categories); a scope past it fails the launch, naming it, since
// a clear that cannot list a scope cannot show what in it is owned.
const memoryClearListingMaxBytes = 8 << 20

// memoryNameEach is a clear's listing script over the files it is handed:
// `F`, its path, a size and that many bytes of a skill file's head; `B` and
// its path for every other file, named and never read.
func memoryNameEach() string {
	limit := int64(memorySkillHeadBytes)
	return `for f; do case ${f##*/} in ` + memorySkillFile + `) ;; *) printf 'B%s\0' "$f"; continue;; esac; ` +
		`if [ -L "$f" ] || [ ! -f "$f" ]; then printf 'B%s\0' "$f"; continue; fi; ` +
		`n=$(wc -c < "$f" | tr -d ' ') || continue; if ` + sizePast("n", limit) + `; then n=` +
		strconv.FormatInt(limit, 10) + `; elif ` + sizeWithin("n", limit) + `; then :; else printf 'B%s\0' "$f"; ` +
		`continue; fi; printf 'F%s\0%s\0' "$f" "$n"; head -c "$n" -- "$f"; done`
}

// listMemory lists row's scopes in box, whose keyed scopes keys names,
// keeping what lies in a scope and outside the row's never-carried globs.
func listMemory(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	keys map[string]string) (memoryRead, error) {
	return listScopes(ctx, box, paths, row, keys, memoryListScopes(paths, row, keys), memoryListEach(),
		memoryListingMaxBytes)
}

// listScopes lists scopes of row in box with each ([memoryListCommand]),
// reading at most bound bytes of the listing.
func listScopes(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore, keys map[string]string,
	scopes []memoryListScope, each string, bound int64) (memoryRead, error) {
	if err := execOK(ctx, box, memoryListCommand(row.Root(paths), paths.memoryListing(), scopes, each),
		"listing the seat's memory"); err != nil {
		return memoryRead{}, err
	}
	body, err := box.OpenFile(ctx, paths.memoryListing())
	if err != nil {
		return memoryRead{}, fmt.Errorf("executor: reading the listing of the seat's memory: %w", err)
	}
	defer func() { _ = body.Close() }()
	read := memoryRead{files: map[string]string{}, complete: true}
	limited := &io.LimitedReader{R: body, N: bound}
	r := bufio.NewReader(limited)
	for {
		kind, err := r.ReadByte()
		if errors.Is(err, io.EOF) {
			read.complete = limited.N > 0
			return read, nil
		}
		name, err := r.ReadString(0)
		if err != nil {
			read.complete = false
			return read, nil
		}
		rel := strings.TrimPrefix(strings.TrimSuffix(name, "\x00"), "./")
		switch kind {
		case 'C':
			read.inCheckout = append(read.inCheckout, rel)
			continue
		case 'S':
			read.otherKeys = append(read.otherKeys, rel)
			continue
		}
		rel = row.toStored(rel, keys)
		var content string
		if kind == 'F' {
			size, err := r.ReadString(0)
			n, convErr := strconv.Atoi(strings.TrimSuffix(size, "\x00"))
			if err != nil || convErr != nil || n < 0 || n > executorkeep.HarnessFileMaxBytes {
				read.complete = false
				return read, nil
			}
			buf := make([]byte, n)
			if _, err = io.ReadFull(r, buf); err != nil {
				read.complete = false
				return read, nil
			}
			content = string(buf)
		}
		if _, in := row.scopeOf(paths, rel); !in {
			continue
		}
		switch {
		case !executorkeep.ValidHarnessPath(rel) || (kind != 'F' && kind != 'B'):
			read.unread = append(read.unread, rel)
		case kind == 'B':
			read.tooLarge = append(read.tooLarge, rel)
		default:
			read.files[rel] = content
		}
	}
}

// clearMemory removes the box's record of an earlier launch's restore and,
// where this launch carries the seat's memory, empties its scopes: the
// stored set is the seat's memory, and what an earlier job left in the box
// was taken at its end or is lost with it. A shared scope keeps what its
// owners are shown to own ([Runner.clearShared]).
func (r *Runner) clearMemory(ctx context.Context, box sandbox.Sandbox, paths Paths,
	req sandbox.RunRequest) (map[string]string, error) {
	row, on := memoryOf(r.harness.Name())
	on = on && req.Memory != nil
	var setup map[string]string
	if on {
		var err error
		if setup, err = memorySetup(ctx, box, paths, row, req.MemorySetup); err != nil {
			return nil, err
		}
	}
	q := shellword.Quote
	cmd := "rm -f -- " + q(paths.memoryLaunchRecord()) + " " + q(paths.memoryListing()) + " " + q(paths.memoryOwnerRead())
	if on {
		for _, s := range row.Scopes {
			if s.Shared {
				continue
			}
			dir := path.Join(row.Root(paths), s.Dir)
			rm := "rm -rf -- " + q(dir)
			if checkout := memoryInCheckout(paths, dir); checkout != "" {
				rm = "{ " + checkout + " || " + rm + "; }"
			}
			cmd += " && " + rm
		}
	}
	if err := execOK(ctx, box, cmd, "emptying the seat's memory"); err != nil || !on || setup == nil {
		return setup, err
	}
	return setup, r.clearShared(ctx, box, paths, row, req, setup)
}

// clearShared empties row's shared scopes in box of everything no owner is
// shown to own, ON A FIRST LAUNCH TOO: what another seat or an older build
// left there would otherwise load into this seat's run, and be taken for its
// own. Kept are the harness's own files ([memoryStore.Others]) and its state
// ([memoryStore.Never]), what the run's script installs ([memoryStore.Installs]),
// and what the box's setup left there (setup, [memorySetup]); a directory
// emptied is removed. A scope in a checkout is the repository's.
func (r *Runner) clearShared(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	req sandbox.RunRequest, setup map[string]string) error {
	scopes := sharedListScopes(paths, row)
	if len(scopes) == 0 {
		return nil
	}
	read, err := listScopes(ctx, box, paths, row, nil, scopes, memoryNameEach(), memoryClearListingMaxBytes)
	if err != nil {
		return err
	}
	if !read.complete {
		return fmt.Errorf("executor: the seat's shared memory scopes under %s hold more than a clear lists "+
			"(%d bytes of names): nothing in them can be shown to be the harness's, the setup's or the seat's; "+
			"empty them in the box's setup or image", row.Root(paths), memoryClearListingMaxBytes)
	}
	var seeded map[string]bool
	if row.Others != nil {
		if seeded, _, err = row.Others(ctx, box, paths, read, nil); err != nil {
			return err
		}
	}
	var installs map[string]string
	if row.Installs != nil {
		if installs, err = row.Installs(req); err != nil {
			return err
		}
	}
	root := row.Root(paths)
	listed := read.listed()
	kept := map[string]bool{}
	for p := range listed {
		_, placed := setup[row.homeRel(paths, p)]
		kept[p] = placed || seeded[p] || installedIn(installs, p)
	}
	// A SKILL NO OWNER NAMES GOES WHOLE, its never-listed state (.git, its
	// dependencies) with it, unless something kept lies under it.
	var keptPaths, whole []string
	for p, k := range kept {
		if k {
			keptPaths = append(keptPaths, p)
		}
	}
	for p := range listed {
		if dir := path.Dir(p); path.Base(p) == memorySkillFile && !kept[p] &&
			!slices.ContainsFunc(keptPaths, func(k string) bool { return within(k, dir) }) {
			whole = append(whole, dir)
		}
	}
	var gone []string
	for _, p := range slices.Sorted(maps.Keys(listed)) {
		if !kept[p] && !slices.ContainsFunc(whole, func(dir string) bool { return within(p, dir) }) {
			gone = append(gone, "-f -- "+shellword.Quote(path.Join(root, p)))
		}
	}
	for _, dir := range slices.Sorted(slices.Values(whole)) {
		gone = append(gone, "-rf -- "+shellword.Quote(path.Join(root, dir)))
	}
	q := shellword.Quote
	cmds := make([]string, 0, len(gone)+len(scopes))
	for _, rm := range gone {
		cmds = append(cmds, "rm "+rm)
	}
	for _, s := range scopes {
		dir := q(path.Join(root, s.dir))
		cmds = append(cmds, `if [ -d `+dir+` ]; then find `+dir+` -depth -mindepth 1 -type d -exec rmdir -- {} + `+
			`2>/dev/null; fi; :`)
	}
	for len(cmds) > 0 {
		n, size := 1, len(cmds[0])
		for ; n < len(cmds) && size+len(cmds[n]) < memoryRemoveCommandBytes; n++ {
			size += len(cmds[n]) + 4
		}
		if err := execOK(ctx, box, strings.Join(cmds[:n], " && "),
			"emptying the seat's shared memory of what no owner names"); err != nil {
			return err
		}
		cmds = cmds[n:]
	}
	return nil
}

// memoryRemoveCommandBytes bounds one removal command, well under the 128 KiB
// a single argument may take on Linux (MAX_ARG_STRLEN), which the box's shell
// is handed its command as.
const memoryRemoveCommandBytes = 64 << 10

// restoreMemory writes req's memory into box after its config, skipping a
// path the config delivered or the run's script installs, and records the
// restore, answering its record's digest; empty where the launch carries no
// memory.
func (r *Runner) restoreMemory(ctx context.Context, box sandbox.Sandbox, paths Paths,
	req sandbox.RunRequest, setup map[string]string) (string, error) {
	mem := req.Memory
	row, on := memoryOf(r.harness.Name())
	if !on || mem == nil {
		return "", nil
	}
	keys, err := memoryKeys(ctx, box, paths, row)
	if err != nil {
		return "", err
	}
	delivered, err := listMemory(ctx, box, paths, row, keys)
	if err != nil {
		return "", err
	}
	rec := memoryLaunch{Harness: r.harness.Name(), Delivered: map[string]string{},
		Base: map[string]executorkeep.FileBase{}, Keys: keys, Setup: setup}
	for p, content := range delivered.files {
		rec.Delivered[p] = executorkeep.FileDigest(content)
	}
	for _, p := range slices.Concat(delivered.tooLarge, delivered.unread) {
		rec.Delivered[p] = ""
	}
	if row.Installs != nil {
		files, installErr := row.Installs(req)
		if installErr != nil {
			return "", installErr
		}
		rec.Installed = map[string]string{}
		for p, content := range files {
			rec.Installed[p] = executorkeep.FileDigest(content)
		}
	}
	formats := executorkeep.BuiltinFormats()
	root := row.Root(paths)
	var files []sandbox.HarnessMemoryFile
	dirs := map[string]bool{}
	var boxPaths []string
	for _, f := range mem.Files {
		_, isDelivered := rec.Delivered[f.Path]
		scope, in := row.scopeOf(paths, f.Path)
		at, placed := row.toBox(f.Path, keys)
		if !in || !placed || isDelivered || installedIn(rec.Installed, f.Path) || row.sharedUnknown(paths, f.Path, setup) ||
			slices.Contains(delivered.inCheckout, scope.stored()) || !executorkeep.ValidHarnessPath(f.Path) {
			continue
		}
		files, boxPaths = append(files, f), append(boxPaths, path.Join(root, at))
		dirs[path.Dir(path.Join(root, at))] = true
	}
	if len(dirs) > 0 {
		quoted := make([]string, 0, len(dirs))
		for _, d := range slices.Sorted(maps.Keys(dirs)) {
			quoted = append(quoted, shellword.Quote(d))
		}
		if err = execOK(ctx, box, "mkdir -p -- "+strings.Join(quoted, " "), "making the seat's memory directories"); err != nil {
			return "", err
		}
	}
	for i, f := range files {
		if err = box.WriteFile(ctx, boxPaths[i], []byte(f.Content)); err != nil {
			return "", fmt.Errorf("executor: restoring the seat's memory file %q: %w", f.Path, err)
		}
		rec.Base[f.Path] = executorkeep.BaseOf(formats[row.formatOf(f.Path)], f.Content)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return "", fmt.Errorf("executor: recording the seat's memory restore: %w", err)
	}
	if err = box.WriteFile(ctx, paths.memoryLaunchRecord(), raw); err != nil {
		return "", fmt.Errorf("executor: recording the seat's memory restore: %w", err)
	}
	return memoryLaunchDigest(raw), nil
}

// installedIn reports whether p lies in a directory the run's script
// installs, of installed ([memoryLaunch.Installed]).
func installedIn(installed map[string]string, p string) bool {
	for i := range installed {
		if within(p, path.Dir(i)) {
			return true
		}
	}
	return false
}

// readIfAny is the regular file at p in box, at most a file's bound of it,
// and empty where there is none: an owner's record the harness writes only
// once it has something to record.
func readIfAny(ctx context.Context, box sandbox.Sandbox, paths Paths, p string) ([]byte, error) {
	q := shellword.Quote
	if err := execOK(ctx, box, `mkdir -p -- `+q(path.Dir(paths.memoryOwnerRead()))+` && { if [ -f `+q(p)+` ] && [ ! -L `+
		q(p)+` ]; then head -c `+strconv.Itoa(executorkeep.HarnessFileMaxBytes)+` -- `+q(p)+`; fi; } > `+
		q(paths.memoryOwnerRead()), "reading "+path.Base(p)); err != nil {
		return nil, err
	}
	return box.ReadFile(ctx, paths.memoryOwnerRead())
}

// memoryKeys is each keyed scope of row's directory in box, by its Dir,
// from the realpath of the box's workspace, the harness's working directory;
// a scope whose rule is not measured for that path is named by none.
func memoryKeys(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore) (map[string]string, error) {
	keys := map[string]string{}
	realpath, resolved := "", false
	for _, s := range row.Scopes {
		if s.Key == nil {
			continue
		}
		if !resolved {
			ws := shellword.Quote(path.Join(paths.Home, sandbox.WorkspaceSubdir))
			res, err := box.Exec(ctx, "mkdir -p -- "+ws+" && cd -- "+ws+" && pwd -P", sandbox.ExecOptions{})
			if err == nil && res.ExitCode != 0 {
				err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
			}
			if err != nil {
				return nil, fmt.Errorf("executor: resolving the box's workspace for its memory: %w", err)
			}
			realpath, resolved = strings.TrimSuffix(res.Stdout, "\n"), true
		}
		if k, ok := s.Key(realpath); ok {
			keys[s.Dir] = k
		}
	}
	return keys, nil
}

// recordedKeys is what of recorded, a launch record's keys, names a keyed
// scope's directory: one path element each, since the record is the box's to
// rewrite (a record that is not the launch's applies nothing, but the take
// still lists the box by it).
func (row memoryStore) recordedKeys(recorded map[string]string) map[string]string {
	keys := map[string]string{}
	for _, s := range row.Scopes {
		k := recorded[s.Dir]
		if s.Key != nil && k != "" && k != "." && k != ".." && !strings.Contains(k, "/") &&
			executorkeep.ValidHarnessPath(path.Join(s.Dir, k)) {
			keys[s.Dir] = k
		}
	}
	return keys
}

// memoryOtherKeysNamedMax bounds the directories beside a keyed scope's own
// one take names, the rest counted: one appears only where the harness was
// started in this box from elsewhere than the workspace, so a few show where,
// and the bound keeps them from crowding the take's files out of the
// [executorkeep.LeftOutNamedMax] it names.
const memoryOtherKeysNamedMax = 4

// memoryLaunchDigest is a launch record's digest, as the run's record holds it.
func memoryLaunchDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// TakeMemory takes the seat's memory from box at the job's end
// ([sandbox.MemoryTaker]): each file whose content, scrubbed of scrub, is not
// its base, each base file the listing no longer holds where the listing is
// whole, and each file it cannot take, named. A box with no record of a
// restore takes nothing.
func (r *Runner) TakeMemory(ctx context.Context, box sandbox.Sandbox, scrub []string) (sandbox.MemoryTake, error) {
	row, on := memoryOf(r.harness.Name())
	if !on {
		return sandbox.MemoryTake{}, nil
	}
	paths := PathsFor(box)
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	switch {
	case err != nil:
		return sandbox.MemoryTake{}, fmt.Errorf("executor: reading the box's record of its memory restore: %w", err)
	case len(raw) == 0:
		return sandbox.MemoryTake{}, nil
	}
	take := sandbox.MemoryTake{Harness: r.harness.Name(), Launch: memoryLaunchDigest(raw)}
	var rec memoryLaunch
	// A RECORD THAT DOES NOT READ is taken as an empty one: its digest is not
	// the launch's, so the take names every file it would have applied.
	_ = json.Unmarshal(raw, &rec)
	keys := row.recordedKeys(rec.Keys)
	read, err := listMemory(ctx, box, paths, row, keys)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	skipped := map[string]bool{}
	for _, s := range row.Scopes {
		if _, ok := s.inBox(keys); !ok {
			skipped[s.stored()] = true
			take.LeftOut.Add(s.stored(), executorkeep.LeftUnkeyed)
		}
	}
	for _, p := range read.inCheckout {
		skipped[p] = true
		take.LeftOut.Add(p, executorkeep.LeftInCheckout)
	}
	for _, s := range row.Scopes {
		if s.Shared && rec.Setup == nil {
			skipped[s.stored()] = true
			take.LeftOut.Add(s.stored(), executorkeep.LeftSetupUnknown)
		}
	}
	read = read.without(func(p string) bool { return row.sharedUnknown(paths, p, rec.Setup) })
	for i, p := range read.otherKeys {
		if i == memoryOtherKeysNamedMax {
			take.LeftOut.Count(len(read.otherKeys) - i)
			break
		}
		take.LeftOut.Add(p, executorkeep.LeftOtherKey)
	}
	if take.Web, err = streamShows(ctx, box, paths.Stream(), row.WebMarks); err != nil {
		return sandbox.MemoryTake{}, err
	}
	var seeded, shadowing map[string]bool
	if row.Others != nil {
		launched := maps.Clone(rec.Delivered)
		if launched == nil {
			launched = map[string]string{}
		}
		maps.Copy(launched, rec.Installed)
		if seeded, shadowing, err = row.Others(ctx, box, paths, read, launched); err != nil {
			return sandbox.MemoryTake{}, err
		}
	}
	scrubber := newScrubber(scrub)
	for _, p := range slices.Sorted(maps.Keys(read.files)) {
		content := read.files[p]
		if was, ok := rec.Delivered[p]; ok {
			if was != executorkeep.FileDigest(content) {
				take.LeftOut.Add(p, executorkeep.LeftDelivered)
			}
			continue
		}
		if installedIn(rec.Installed, p) {
			if rec.Installed[p] != executorkeep.FileDigest(content) {
				take.LeftOut.Add(p, executorkeep.LeftDelivered)
			}
			continue
		}
		if was, ok := rec.Setup[row.homeRel(paths, p)]; ok {
			if was != "" && was != executorkeep.FileDigest(content) {
				take.LeftOut.Add(p, executorkeep.LeftDelivered)
			}
			continue
		}
		if seeded[p] {
			continue
		}
		if shadowing[p] {
			take.LeftOut.Add(p, executorkeep.LeftDelivered)
			continue
		}
		if !utf8.ValidString(content) {
			take.LeftOut.Add(p, executorkeep.LeftNotText)
			continue
		}
		content = redact.Secrets(scrubber.apply(content))
		base, had := rec.Base[p]
		digest := executorkeep.FileDigest(content)
		if had && base.Digest == digest {
			continue
		}
		scope, _ := row.scopeOf(paths, p)
		change := executorkeep.FileChange{Path: p, Kind: scope.Kind, Format: row.formatOf(p), Digest: digest,
			Size: int64(len(content)), Captured: &content}
		if had {
			change.Base = &base
		}
		take.Changes = append(take.Changes, change)
	}
	theirs := func(p string) bool {
		_, delivered := rec.Delivered[p]
		_, placed := rec.Setup[row.homeRel(paths, p)]
		return delivered || placed || seeded[p] || installedIn(rec.Installed, p)
	}
	for _, p := range read.tooLarge {
		if !theirs(p) {
			take.LeftOut.Add(p, executorkeep.LeftTooLarge)
		}
	}
	for _, p := range read.unread {
		if !theirs(p) {
			take.LeftOut.Add(p, executorkeep.LeftBadPath)
		}
	}
	if !read.complete {
		return take, nil
	}
	listed := read.listed()
	for _, p := range slices.Sorted(maps.Keys(rec.Base)) {
		scope, _ := row.scopeOf(paths, p)
		if listed[p] || skipped[scope.stored()] {
			continue
		}
		base := rec.Base[p]
		take.Changes = append(take.Changes, executorkeep.FileChange{Path: p, Kind: scope.Kind,
			Format: row.formatOf(p), Base: &base})
	}
	return take, nil
}

// streamShows reports whether the run's stream at stream holds any of marks.
func streamShows(ctx context.Context, box sandbox.Sandbox, stream string, marks []string) (bool, error) {
	if len(marks) == 0 {
		return false, nil
	}
	// A RUN WITH NO STREAM SHOWS NOTHING (exit 1); grep's own failure is 2.
	cmd := "[ -f " + shellword.Quote(stream) + " ] || exit 1; grep -q -F"
	for _, m := range marks {
		cmd += " -e " + shellword.Quote(m)
	}
	res, err := box.Exec(ctx, cmd+" -- "+shellword.Quote(stream), sandbox.ExecOptions{})
	switch {
	case err != nil:
		return false, fmt.Errorf("executor: reading whether the run used its web tools: %w", err)
	case res.ExitCode > 1:
		return false, fmt.Errorf("executor: reading whether the run used its web tools: exit %d: %s", res.ExitCode,
			firstLine(res.Stderr, transcriptDetailLimit))
	}
	return res.ExitCode == 0, nil
}
