package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// QWEN CODE'S PROJECT MEMORY IS KEYED BY THE BOX'S PATH, BY ITS RELEASE'S
// RULE: `<base>/projects/<key>/memory/`, the key `sanitizeCwd` of its project
// root, each UTF-16 unit but an ASCII letter or digit a hyphen, on 0.28.4 to
// 0.29.3; from 0.29.4 (`getProjectKey`) that cut to 120 units, a hyphen and
// the first 16 hex digits of the root's SHA-256. Read in every stable
// release's bundle from 0.28.4 to 0.30.9, the first to hash being 0.29.4;
// measured on 0.28.4, 0.29.3, 0.29.4 and 0.30.9 (testdata/qwen/<release>/
// key/measured.txt, every line of which [qwenProjectKey] reproduces). The run
// pins the root to its working directory and the base to
// [Paths.QwenMemoryDir], so a `.git` above the workspace never moves the key
// and the memory holds nothing but memory ([QwenCode.Pins]). The set holds the
// directory as [memoryKeyToken], so a seat's notes follow it across an update.

// qwenKeyHashedFrom is the first release keying by [qwenHashedKey]. A newer
// release than any measured keeps the newest rule: every release read since
// 0.29.4 holds it, and were it to go stale, that release's runs would lose
// only what leaving them unkeyed loses every one of them: the seat's project
// notes unread and its new ones untaken.
const qwenKeyHashedFrom = "0.29.4"

// qwenKeyNewestRead is the newest release whose bundle was read and whose key
// was measured. A pre-release of it or a later one keys by the newest rule, as
// a later release does; an older one may lie before a rule's first release.
const qwenKeyNewestRead = "0.30.9"

// The hashed key's parts, `MAX_PROJECT_KEY_PREFIX` and `PROJECT_KEY_HASH_LENGTH`.
const (
	qwenKeyPrefixMax = 120
	qwenKeyHashHex   = 16
)

// qwenKeyMax is the longest realpath, in UTF-16 units, whose box runs with
// memory on ([qwenMemoryFits]). Past it 0.28.4 and 0.29.3 make no key
// directory, past NAME_MAX's 255 bytes, and write no memory; 0.29.4 keys one
// but records no chat; and 0.30.9 fails the whole session, memory on or off,
// on its chats directory, keyed by the uncut path (measured, the fixtures').
const qwenKeyMax = 255

// qwenMemoryDir is the run's managed memory under the box's home
// ([Paths.QwenMemoryDir]).
const qwenMemoryDir = ".qwen-memory"

// qwenMemoryBase is the variable naming it, and qwenMovedMemory the directory
// it names, under the box's home, where one of the run's memory really lies
// outside it ([memoryStore.Move]).
const (
	qwenMemoryBase  = "QWEN_CODE_MEMORY_BASE_DIR"
	qwenMovedMemory = ".crewlet-qwen-memory"
)

// qwenUserMeta is the user-level dream's gate, under the box's home: 0.28.4
// writes it after any user note is written (measured,
// testdata/qwen/0.28.4/memory/measured.txt) and gates the dream over the user
// notes on its dirtyMutations and lastDreamAt (read, its bundle). Each
// project's gate is its projects/<key>/meta.json, which extraction writes and
// the dream stamps (testdata/qwen/<release>/dream/measured.json), 24 hours after
// lastDreamAt beside five sessions since in the box's chats, which the launch
// hands it (qwendream.go), or on 0.30.9 notes that need compacting, its capacity dream
// (read, each bundle's scheduleDream).
const qwenUserMeta = qwenMemoryDir + "/user-memory-meta.json"

// qwenSkillsDir is where Qwen 0.28.4's and 0.30.9's skill review writes the
// skills it makes, each `auto-skill-<name>/SKILL.md`: the project skills
// directory of the directory it started in, the box's workspace, which it
// lists at the project level beside the home's own (measured,
// testdata/qwen/<release>/dream).
const qwenSkillsDir = sandbox.WorkspaceSubdir + "/.qwen/skills"

// qwenListedName is the name Qwen 0.28.4 lists a skill under: its SKILL.md
// frontmatter's `name:`, which it requires (read, its bundle's
// parseSkillContent), the directory's name standing in where there is none.
func qwenListedName(content, dir string) string { return frontmatterSkillName(content, dir) }

// qwenReserved reports whether name is the run's namespace's, which Qwen lists
// the run's own skills under ([qwenSkillName]) from a directory of its user
// level. 0.28.4 lists one skill of a name, a project skill's first (read: its
// bundle's collectCachedSkills, levels project, user, extension, bundled), so
// a seat's of that name would hide the run's ([memoryStore.Reserved]).
func qwenReserved(name string) bool { return strings.HasPrefix(name, sandbox.SkillNamespace+"-") }

// qwenMemoryFits reports whether a box whose workspace is realpath runs
// with Qwen's memory on, whatever its release ([qwenKeyMax]): one unit for
// each UTF-16 unit, whatever its class, so no unmeasured character turns a
// box's memory off. A box it does not fit leaves its project scope out of the
// take as unkeyed, as [qwenProjectKey] names it none.
func qwenMemoryFits(realpath string) bool {
	return len(utf16.Encode([]rune(realpath))) <= qwenKeyMax
}

// The classes of character the key's measurement covers, each with a measured
// example in testdata/qwen/<release>/key/measured.txt.
const (
	qwenKeyKept     = "kept"     // an ASCII letter or digit
	qwenKeyASCII    = "ascii"    // ASCII punctuation, the space and the tab: one hyphen
	qwenKeyTwoByte  = "two-byte" // one UTF-16 unit: one hyphen
	qwenKeyFourByte = "four-byte"
)

// qwenKeyClasses are the classes [qwenKeyClass] names.
var qwenKeyClasses = []string{qwenKeyKept, qwenKeyASCII, qwenKeyTwoByte, qwenKeyFourByte}

// qwenKeyClass is r's class, "" for one no measurement covers: an ASCII
// control character but the tab, and a character of three UTF-8 bytes.
func qwenKeyClass(r rune) string {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		return qwenKeyKept
	case r == '\t', ' ' <= r && r <= '~':
		return qwenKeyASCII
	case r < 0x80:
		return ""
	case r < 0x800:
		return qwenKeyTwoByte
	case r < 0x10000:
		return ""
	}
	return qwenKeyFourByte
}

// qwenProjectKey is the directory the box's Qwen keeps the project memory
// of its working directory in, from the launch's facts: its realpath, keyed
// by the rule of the release the box runs. False for a release no rule was
// measured for (none printed, a pre-release of one before [qwenKeyNewestRead],
// one older than this build runs), a path that is not absolute UTF-8 or holds
// a character of no class [qwenKeyClass] names, and a box that runs with
// memory off. Where this may not be the directory the run wrote, the take
// looks for that one ([qwenStatedProjects]).
func qwenProjectKey(f memoryFacts) (string, bool) {
	sanitized, ok := qwenSanitized(f.Realpath)
	_, read := releaseNumbers(f.Release)
	_, pre := releaseNumbers(f.Prerelease)
	switch {
	case !ok || !qwenMemoryFits(f.Realpath):
		return "", false
	case !read && pre && releaseAtLeast(f.Prerelease, qwenKeyNewestRead):
		return qwenHashedKey(sanitized, f.Realpath), true
	case !read || !releaseAtLeast(f.Release, qwenRelease()):
		return "", false
	case releaseAtLeast(f.Release, qwenKeyHashedFrom):
		return qwenHashedKey(sanitized, f.Realpath), true
	}
	return sanitized, true
}

// qwenKeyRuled reports whether [qwenProjectKey] names the directory of a box
// of these facts by the rule of a release whose bundle was read, so the box's
// Qwen keeps its notes there and nowhere else. The fixtures alone guard that
// ([TestQwensProjectKeyIsTheMeasuredOne]): were such a rule wrong, no take
// would find the notes, each naming their directory `other_key`.
func qwenKeyRuled(f memoryFacts) bool {
	_, read := releaseNumbers(f.Release)
	_, keyed := qwenProjectKey(f)
	return read && keyed && releaseAtLeast(qwenKeyNewestRead, f.Release)
}

// qwenHashedKey is the key from 0.29.4: sanitized, which holds one ASCII byte
// for each UTF-16 unit, cut at [qwenKeyPrefixMax] units, a hyphen and the
// first [qwenKeyHashHex] hex digits of the SHA-256 of realpath's UTF-8.
func qwenHashedKey(sanitized, realpath string) string {
	sum := sha256.Sum256([]byte(realpath))
	return sanitized[:min(len(sanitized), qwenKeyPrefixMax)] + "-" + hex.EncodeToString(sum[:])[:qwenKeyHashHex]
}

// qwenSanitized is `sanitizeCwd` of realpath, and false where the path is not
// absolute UTF-8 or holds a character of no class [qwenKeyClass] names.
func qwenSanitized(realpath string) (string, bool) {
	if !strings.HasPrefix(realpath, "/") || !utf8.ValidString(realpath) {
		return "", false
	}
	var key strings.Builder
	for _, r := range realpath {
		switch qwenKeyClass(r) {
		case qwenKeyKept:
			key.WriteRune(r)
		case qwenKeyASCII, qwenKeyTwoByte:
			key.WriteByte('-')
		case qwenKeyFourByte:
			key.WriteString("--") // a surrogate pair, two UTF-16 units
		default:
			return "", false
		}
	}
	return key.String(), true
}

// qwenProjects is the Dir of Qwen's keyed project scope, its stated one, under
// the box's home.
const qwenProjects = qwenMemoryDir + "/projects"

// qwenStatedProjects is where the box's Qwen kept its project notes in the
// run of the box's last launch ([memoryStore.Stated]): the directory under
// projects/ that launch did not place them in, where the run left the
// launch's own place alone ([memoryStore.wroteWherePlaced]) and its Qwen may
// key otherwise ([qwenRekeyed]). Any other is a Qwen started elsewhere in the
// box, the model's own `qwen -p` in a checkout, which a take names
// `other_key`. The launch empties projects/ first; one that could not empty it
// says nothing of what it finds. Of several, or where Qwen was updated to a
// release whose rule was read, the one a measured rule names for the box's
// workspace, where exactly one is, else unread, or silent after such an update.
// A link counts as its directory and is then refused ([alsoCommand]); beside
// the one directory no measured rule tells from it, it is a stray.
func qwenStatedProjects(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	now func() (memoryFacts, error)) (string, statedRead, error) {
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	switch {
	case err != nil && setupRecordRefused(err):
		return "", statedUnread, nil
	case err != nil:
		return "", "", fmt.Errorf("executor: reading the box's record of its memory restore: %w", err)
	}
	var rec memoryLaunch
	_ = json.Unmarshal(raw, &rec) // one that does not read is no record, as a take reads it
	at := slices.IndexFunc(row.Scopes, func(s memoryScope) bool { return s.Dir == qwenProjects })
	// NO QWEN LAUNCH, so no run of its to speak of, or one that left projects/
	// as it stood: a directory there may be older than its run.
	if rec.Harness != QwenCodeName || at < 0 || slices.Contains(rec.Uncleared, row.Scopes[at].stored()) {
		return "", statedSilent, nil
	}
	row = row.recorded(rec)
	projects := row.Scopes[at].at()
	places, _ := row.recordedPlaces(rec.Places, rec.Left)
	own, placed := places[qwenProjects]
	links, err := rec.setupLinksNow(ctx, box, paths)
	if err != nil {
		return "", "", err
	}
	if row.behindLinks(paths, places, links)[row.Scopes[at].stored()] {
		return "", statedSilent, nil // the setup left a link here: what it leads to is a person's
	}
	q := shellword.Quote
	res, err := box.Exec(ctx, `w=$(cd -P -- `+q(path.Join(paths.Home, sandbox.WorkspaceSubdir))+
		` 2>/dev/null && pwd -P) && printf 'W%s\0' "$w"
cd -P -- `+q(path.Join(paths.Home, projects))+` 2>/dev/null || exit 0
for d in * .[!.]* ..?*; do if [ -d "$d" ] || [ -L "$d" ]; then if [ -L "$d" ]; then printf L; fi; printf 'D%s\0' "$d"; fi; done; exit 0`,
		sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return "", "", fmt.Errorf("executor: reading where Qwen kept the seat's project notes: %w", err)
	}
	var realpath string
	var made, linkedKeys []string
	for w := range strings.SplitSeq(res.Stdout, "\x00") {
		d, linked := strings.CutPrefix(w, "L")
		switch {
		case strings.HasPrefix(w, "W"):
			realpath = w[1:]
		case strings.HasPrefix(d, "D") && path.Join(projects, d[1:]) != own:
			made = append(made, d[1:])
			if linked {
				linkedKeys = append(linkedKeys, d[1:])
			}
		}
	}
	if len(made) == 0 {
		return "", statedSilent, nil
	}
	if placed {
		var wrote bool
		if wrote, err = row.wroteWherePlaced(ctx, box, paths, rec, row.Scopes[at], places); err != nil || wrote {
			return "", statedSilent, err
		}
	}
	rekeyed, ruled, err := qwenRekeyed(rec.Release, realpath, path.Base(own), now)
	if err != nil || !rekeyed {
		return "", statedSilent, err
	}
	if len(made) > 1 || ruled {
		dirs := slices.DeleteFunc(slices.Clone(made), func(d string) bool { return slices.Contains(linkedKeys, d) })
		made = slices.DeleteFunc(made, func(d string) bool { return !qwenMeasuredKey(realpath, d) })
		if len(made) == 0 && len(dirs) == 1 && !ruled {
			made = dirs
		}
	}
	switch {
	case len(made) == 1:
		return path.Join(paths.Home, projects, made[0]), statedSaid, nil
	case ruled:
		return "", statedSilent, nil
	}
	return "", statedUnread, nil
}

// qwenRekeyed reports whether a run may have kept its notes elsewhere than at
// own, the key its launch, reading release, placed them under ("." for nowhere): always
// where no measured rule did ([qwenKeyRuled]), else only where Qwen was updated
// under the run, its release at the take (now) another. ruled is an update to a
// release whose rule was read, so the notes are where a measured rule names. A
// take whose Qwen says no release shows no update, so it adopts nothing; nor
// does a launch (now nil), which cannot tell an update under the run from one
// since, and keys by the release it reads itself.
//
// THE COST: a clock stepped back between the launch's restore and its record
// makes the restore read as the run's write ([memoryStore.wroteWherePlaced]),
// which refuses a true adoption for that run, its directory named.
func qwenRekeyed(release, realpath, own string, now func() (memoryFacts, error)) (rekeyed, ruled bool, err error) {
	launch := memoryFacts{Realpath: realpath, Release: release}
	if key, _ := qwenProjectKey(launch); !qwenKeyRuled(launch) || own != key {
		return true, false, nil
	}
	if now == nil {
		return false, false, nil
	}
	f, err := now()
	switch {
	case errors.Is(err, errFactsUnread), err == nil && f.Release == "" && f.Prerelease == "":
		return false, false, nil
	case err != nil:
		return false, false, err
	}
	return f.Release != release, qwenKeyRuled(f), nil
}

// qwenMeasuredKey reports whether dir is realpath's key by a measured rule.
func qwenMeasuredKey(realpath, dir string) bool {
	sanitized, ok := qwenSanitized(realpath)
	return ok && (dir == sanitized || dir == qwenHashedKey(sanitized, realpath))
}
