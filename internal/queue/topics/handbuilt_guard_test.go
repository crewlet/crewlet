package topics_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go/ast"
	"go/parser"
	"go/token"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// TestNoPackageBuildsASubjectByHand fails the build when any package outside
// this one writes a Crewlet subject or consumer-group name as a string
// literal (an *ast.BasicLit in non-test code under internal/ and cmd/): names
// that disagree raise nothing, the publish lands where nobody reads.
//
// Markers are DERIVED from this package's exported constants. A dotted marker
// matches where a subject could continue ([containsSubject]); a dotless one
// (agent-, -control) matches by SHAPE, since "agent-only field" is a sentence,
// and another system's word of that shape goes in [anotherVocabulary]. Not
// seen: subjects assembled from variables, web/ and generated code, short
// fragments, and TEST code, deliberately (an allowance list would outgrow the
// drift). DELETE the guard rather than weaken it if its subject goes away.
func TestNoPackageBuildsASubjectByHand(t *testing.T) {
	t.Parallel()

	root := sourcetree.Root(t)
	markers := subjectMarkers(t, filepath.Join(root, "internal", "queue", "topics"))

	// A guard asserting an ABSENCE passes identically when the thing is
	// absent and when the guard has stopped working. These assertions are
	// what tell those apart, and the controls are the strongest: they run
	// the matcher on strings whose verdict is known, so a matcher that has
	// gone inert fails here rather than certifying a clean tree.
	//
	// THE STATE LOGS ARE IN THIS LIST TOO, and the iam log's is why the list
	// is worth keeping as the domains multiply: a namespace three tokens
	// deep is the shape [markersFor]'s original two-segment truncation got
	// wrong, so each new one is asserted rather than assumed to have been
	// derived.
	for _, want := range []string{
		"crewlet.agent", "crewlet.events", "crewlet.notifications",
		"crewlet.config", "dlq.", ".inbox", ".control", "agent-",
		"crewlet.tracker.log", "crewlet.pages.log", "crewlet.iam.log",
		"crewlet.chat.log", "crewlet.executor.log", "crewlet.code.log",
		"crewlet.access.log", "crewlet.atlas.log", "crewlet.advisor.log", "crewlet.rooms",
		"crewlet.people.using", "crewlet.browser",
	} {
		if !markers[want] {
			t.Errorf("marker %q was not derived from topics.go's constants; the "+
				"derivation no longer recognises the grammar it is meant to cover", want)
		}
	}
	for _, positive := range []string{
		"crewlet.agent.alice.inbox", "crewlet.agent.", "crewlet.events.>",
		"crewlet.notifications.inbound", "crewlet.config.>", "dlq.x.y",
		"agent-", "agent-alice", "agent-alice-control",
		// The state logs: a leaf, a wildcard, and a format string a
		// hand-built subject would come from.
		"crewlet.tracker.log.task.x", "crewlet.tracker.vectors.>",
		"crewlet.pages.log.%s.%s", "crewlet.usage.log.day",
		"crewlet.code.log.repo.x",
		"crewlet.iam.log.person.0f3c", "crewlet.iam.log.session.0f3c",
		"crewlet.iam.log.>",
		"crewlet.chat.log.message.x", "crewlet.chat.log.%s.%s",
		"crewlet.executor.log.conversation.x", "crewlet.executor.log.%s.%s",
		"crewlet.access.log.told.x", "crewlet.access.log.%s.%s",
		"crewlet.atlas.log.entry.x", "crewlet.atlas.log.%s.%s",
		"crewlet.advisor.log.finding.x", "crewlet.advisor.log.%s.%s",
		"crewlet.rooms.artifact.0f3c", "crewlet.rooms.chat.0f3c", "crewlet.rooms.ask", "crewlet.people.using",
		"crewlet.browser.live.0f3c", "crewlet.browser.view.node-a", "crewlet.browser.input.node-a",
		// A leaf suffix: the base of a concatenation, and the end of a
		// format string a seat's subject would come from.
		".inbox", "crewlet.agent.%s.control",
	} {
		if _, hit := violation(markers, positive); !hit {
			t.Errorf("control: %q is a hand-built name and the matcher did not flag it", positive)
		}
	}
	// AND WHAT THE BUILDERS THEMSELVES PRODUCE, so a grammar change that
	// moved a log's subjects out from under the markers fails here rather
	// than leaving every hand-written copy of the new shape unseen.
	for _, built := range []string{
		topics.TrackerLogSubject("task", "x"),
		topics.PagesLogSubject("page", "x"),
		topics.CodeLogSubject("repo", "x"),
		topics.IamLogSubject("person", "x"),
		topics.LogSubject(topics.UsageLogPrefix, "day", "x"),
		topics.TrackerVectorsWildcard,
		topics.ChatLogSubject("message", "x"),
		topics.ChatLogWildcard,
		topics.ExecutorLogSubject("conversation", "x"),
		topics.ExecutorLogWildcard,
		topics.AccessLogSubject("told", "x"),
		topics.AccessLogWildcard,
		topics.AtlasLogSubject("entry", "x"),
		topics.AtlasLogWildcard,
		topics.AdvisorLogSubject("finding", "x"),
		topics.AdvisorLogWildcard,
		topics.PresenceSubject("artifact", uuid.New()),
		topics.PresenceSubject("chat", uuid.New()),
		topics.PresenceAsk,
		topics.PeopleUsing,
		topics.BrowserLive(uuid.New()),
	} {
		if _, hit := violation(markers, built); !hit {
			t.Errorf("control: the builder's own output %q is not flagged when "+
				"written as a literal", built)
		}
	}
	for _, negative := range []string{
		"crewlet.db",
		"https://docs.crewlet.com/engine/latest/schema/bootstrap.schema.json",
		"agent-only field set on a human seat",
		"Maximum depth of agent-to-agent delegation chains.",
		"github.com/crewlet/crewlet/internal/queue/topics",
		"Prefix on each bot username, e.g. agent-.",
		// A name that STARTS like a subject and continues into
		// something a subject never contains. The OTel resource
		// attribute below is the real one; the others are the shape.
		"crewlet.agent_handle=",
		"crewlet.agent_handle",
		"crewlet.events_seen",
		// The same shape one token deeper, which is what a state log's
		// namespace looks like: a metric under crewlet.iam.* is not a
		// subject, and flagging it is how a guard gets switched off.
		"crewlet.iam.log_lag",
		"crewlet.iam_people",
		"crewlet.chat.log_lag",
		// The presence hub's own metrics, which share no head with its
		// subjects: what the subject space was moved off for.
		"crewlet.presence.frames",
		"crewlet.presence.rooms",
		// Names that begin like a log's subject and are not one: the
		// engine's own environment variables, and words.
		"CREWLET_LOG_LEVEL",
		"CREWLET_LOG_FILE",
		"crewlet.log",
		"crewlet.tracker.logged",
		// Another grammar's dotted name carrying a leaf suffix's word
		// mid-name: OpenCode's API methods, in the script that cancels a
		// run's undelivered notes. A subject never continues past its leaf.
		`opencode api --server "$url" session.inbox.list --param sessionID=`,
		"session.inbox.cancel",
	} {
		if marker, hit := violation(markers, negative); hit {
			t.Errorf("control: %q is not a subject but the matcher flagged it on %q",
				negative, marker)
		}
	}

	found := walkForLiterals(t, root, markers)

	if found.files == 0 {
		t.Fatal("parsed no source files — this guard was certifying nothing. Check the " +
			"module root and the internal/ and cmd/ globs")
	}
	if found.literals == 0 {
		t.Fatal("found no string literals to inspect. The walk keys on *ast.BasicLit of " +
			"kind STRING; if that stopped matching, every file reads as literal-free and " +
			"the guard passes forever having examined nothing")
	}

	for _, v := range found.hits {
		key := driftKey{v.pkg, v.literal}
		if _, known := acknowledgedDrift[key]; known {
			continue
		}
		if _, theirs := anotherVocabulary[key]; theirs {
			continue
		}
		t.Errorf("%s: package %s builds the subject %q by hand.\n"+
			"\tuse internal/queue/topics — a producer and a consumer that disagree "+
			"about a name never raise, the publish just lands where nobody reads",
			v.pos, v.pkg, v.literal)
	}

	// Both lists are exact in BOTH directions. An entry whose drift has been
	// fixed, or whose word is no longer written, must be deleted, or the list
	// becomes a place where a future violation can hide behind a stale excuse.
	seen := map[driftKey]bool{}
	for _, v := range found.hits {
		seen[driftKey{v.pkg, v.literal}] = true
	}
	for key, why := range acknowledgedDrift {
		if !seen[key] {
			t.Errorf("acknowledgedDrift still excuses %q in package %s, but the walk no "+
				"longer finds it. Delete the entry — it was: %s", key.literal, key.pkg, why)
		}
	}
	for key, whose := range anotherVocabulary {
		if !seen[key] {
			t.Errorf("anotherVocabulary still declares %q in package %s, but the walk no "+
				"longer finds it. Delete the entry — it was: %s", key.literal, key.pkg, whose)
		}
	}

	t.Logf("scanned %d files / %d string literals in internal/ and cmd/: "+
		"%d hand-built names, %d of them acknowledged drift and %d another vocabulary's words",
		found.files, found.literals, len(found.hits), len(acknowledgedDrift), len(anotherVocabulary))
}

// driftKey names a known hand-built literal by its package rather than its
// file, so moving it within the package does not spuriously fail the guard
// while removing it does.
type driftKey struct{ pkg, literal string }

// acknowledgedDrift is the closed set of hand-built names the guard excuses.
// It is a ratchet, not a permission: nothing may be added without fixing the
// cause, and an entry whose drift is gone fails the test above. EMPTY: the
// last two — the notification and control-plane stream subjects jetstream
// spelled by hand — are built from topics.NotificationsPrefix and
// topics.ConfigPrefix now, like the other three stream subjects beside them.
var acknowledgedDrift = map[driftKey]string{}

// anotherVocabulary is every literal the walk flags that is a word of ANOTHER
// vocabulary, naming no subject or group of this engine's, keyed as drift is,
// each with whose word it is and what reads it.
//
// It is not drift, and nothing here excuses a hand-built name. A dotless marker
// or a leaf suffix is matched by shape ([violation]), so where another system's
// word or a logger's component carries one, no shape tells it from a hand-built
// name: `agent-switched` is as much a seat's group by shape as `agent-alice`,
// and `browser.control` a seat's control subject. Such a word is declared here,
// where the guard reads, rather than respelled where it is used to slip past
// the guard. Exact in both directions, as drift is: an entry the walk no longer
// finds fails, so a declaration goes with its literal.
var anotherVocabulary = map[driftKey]string{
	{"executor", "agent-switched"}: "OpenCode 2's kind of message for a switch of a session's " +
		"agent (`SessionMessage.Info`'s `type`), which a session's transcript reads off its " +
		"export (internal/sandbox/executor/opencodetranscript.go) and this engine never publishes",
	{"cards", "integration-agent-action"}: "a screen of the assistant's link table " +
		"(internal/assistant/cards/links.go), the open_in_app tool's `screen`, which the " +
		"dashboard's link suites replay and this engine never publishes",
	{"catalog", "integration-agent-action"}: "the same link-table screen, keyed in open_in_app's " +
		"record probes (internal/assistant/catalog/interact.go)",
	{"control", "browser.control"}: "the component internal/browser/control's logger names its " +
		"lines with (logging.Get), as browser.screen names the screen's, which a reader of a " +
		"node's log filters on and this engine never publishes",
	{"executor", "agent-memory"}: "the name Claude Code gives the directory of a user's or a " +
		"project's agent memory (internal/sandbox/executor/claudememorydir.go), where a seat's " +
		"memory is placed in its box, which this engine never publishes",
	{"executor", "agent-memory-local"}: "the name Claude Code gives the directory of a start " +
		"directory's local agent memory, beside the last (claudememorydir.go)",
	{"authz", "executors.browser.control"}: "the verb a person's take of a seat's browser is " +
		"decided by (authz.ActionBrowserControl), which a role names and the audit log records, " +
		"and this engine never publishes",
}

type hit struct {
	pos     string
	pkg     string
	literal string
}

type walkResult struct {
	files    int
	literals int
	hits     []hit
}

// walkForLiterals parses the PRODUCTION .go files under internal/ and cmd/ and
// collects the string literals that name a subject or a consumer group.
//
// Production is everything but test code: _test.go files and the *test
// support packages (queuetest, coordtest, …), recognised by directory name and
// skipped whole, so a production package nested under one would go unguarded.
// None exists; if one appears, this is where it has to be taught.
func walkForLiterals(t *testing.T, root string, markers markerSet) walkResult {
	t.Helper()

	topicsDir := filepath.Join(root, "internal", "queue", "topics")
	fset := token.NewFileSet()
	var out walkResult

	for _, tree := range []string{"internal", "cmd"} {
		treeRoot := filepath.Join(root, tree)
		err := sourcetree.Walk(treeRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				base := filepath.Base(path)
				// The grammar's own package is the one place these
				// literals belong, in either half. testdata is not
				// compiled at all.
				if path == topicsDir || base == "testdata" {
					return fs.SkipDir
				}
				if isSupportPackage(base) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Errorf("parse %s: %v", path, err)
				return nil
			}
			out.files++
			ast.Inspect(file, func(n ast.Node) bool {
				if _, isImport := n.(*ast.ImportSpec); isImport {
					// An import path is a string literal that is never a
					// subject; skipping the node beats teaching the
					// matcher about module paths.
					return false
				}
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				out.literals++
				if _, bad := violation(markers, value); bad {
					out.hits = append(out.hits, hit{
						pos:     shortPos(root, fset.Position(lit.Pos()).String()),
						pkg:     file.Name.Name,
						literal: value,
					})
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", tree, err)
		}
	}
	return out
}

// isSupportPackage reports a directory holding test code that does not live
// in _test.go files — the repo's *test convention (queuetest, coordtest,
// storetest, jetstreamtest). Keying on a repo-local naming convention rather
// than on a language construct is a weakness, which is why the walk asserts
// it parsed files and found literals rather than trusting its own reach.
func isSupportPackage(dir string) bool { return strings.HasSuffix(dir, "test") }

// markerSet is what the guard looks for: a dotted marker matched by
// [containsSubject], a dotless one by shape.
type markerSet map[string]bool

// violation reports whether a string literal names a subject or a consumer
// group, and on which marker.
func violation(markers markerSet, value string) (string, bool) {
	for marker := range markers {
		if strings.Contains(marker, ".") {
			if containsSubject(value, marker) {
				return marker, true
			}
			continue
		}
		// A dotless marker ("agent-", "-control") is also ordinary
		// English, so containment alone would flag prose. Require the
		// literal to BE the marker — the base of a concatenation — or to
		// be made only of the characters a wire name may contain, which
		// no sentence and no struct tag is.
		if value == marker {
			return marker, true
		}
		if strings.Contains(value, marker) && isWireName(value) {
			return marker, true
		}
	}
	return "", false
}

// containsSubject reports a dotted marker appearing where a SUBJECT could
// continue, rather than merely as a substring.
//
// A subject prefix is always followed by a `.`, a `>` or the end of the
// value. Plain containment also matches names that merely START the same way
// (`crewlet.agent_handle=`, an OpenTelemetry attribute key), and a guard that
// cries wolf is one somebody silences with an allowance entry.
//
// A LEAF SUFFIX ENDS ITS SUBJECT: a marker starting with a separator (`.inbox`,
// `.control`) names a seat's subject only where the value ends with it. Followed by another segment it is some other grammar's dotted name,
// like OpenCode's `session.inbox.list`.
func containsSubject(value, marker string) bool {
	if strings.HasPrefix(marker, ".") {
		return strings.HasSuffix(value, marker)
	}
	// A marker that already ENDS in a separator carries its own boundary —
	// `dlq.` cannot be the start of a longer word — so containment is the
	// whole test for it.
	if strings.HasSuffix(marker, ".") {
		return strings.Contains(value, marker)
	}
	for at := 0; ; {
		i := strings.Index(value[at:], marker)
		if i < 0 {
			return false
		}
		end := at + i + len(marker)
		if end == len(value) {
			return true
		}
		switch value[end] {
		case '.', '>', '*':
			return true
		}
		at = end
	}
}

// isWireName reports whether every character could appear in a consumer group
// the grammar mints: a handle is ^[a-z0-9][a-z0-9-]*$ and the group affixes
// add nothing else.
func isWireName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		default:
			return false
		}
	}
	return true
}

// subjectMarkers derives what to look for from the grammar's own constants,
// so the guard extends itself when the grammar does.
//
// A constant's value is reduced to the prefix it COMMITS to, with any
// trailing wildcard stripped, so a hand-written wildcard over a domain is
// caught as readily as a hand-written leaf. See [markersFor].
func subjectMarkers(t *testing.T, dir string) markerSet {
	t.Helper()

	values := constStrings(t, dir)
	if len(values) == 0 {
		t.Fatal("derived no constants from the topics package; the guard has nothing to look for")
	}
	markers := markerSet{}
	for _, v := range values {
		for _, m := range markersFor(v) {
			markers[m] = true
		}
	}
	return markers
}

// markersFor reduces one constant to what to look for.
//
// THE WHOLE COMMITTED PREFIX, minus any trailing wildcard, never a fixed
// two-segment truncation: a namespace three deep (crewlet.tracker.log) would
// reduce to crewlet.tracker and flag every metric under crewlet.tracker.* as a
// hand-built subject. A guard that flags a neighbouring grammar gets switched
// off.
//
// A value ending in a separator ALSO yields its dotless form when that is a
// two-segment domain, so "crewlet.agent." still catches a bare "crewlet.agent"
// as a concatenation's base. Not for a deeper namespace, whose prefix already
// carries the boundary, nor a one-segment one like "dlq", ordinary English.
func markersFor(v string) []string {
	if v == "" {
		return nil
	}
	v = strings.TrimRight(v, ">*")
	if v == "" {
		return nil
	}
	out := []string{v}
	if bare, cut := strings.CutSuffix(v, "."); cut &&
		len(strings.Split(bare, ".")) == 2 {
		out = append(out, bare)
	}
	return out
}

// constStrings evaluates every top-level string constant in a package.
//
// It folds concatenation and constant references itself rather than reaching
// for go/types, because the grammar defines its leaves from its prefixes
// (NotificationsInbound = NotificationsPrefix + "inbound") and reading only
// the literals would yield the fragment "inbound" instead of the subject.
func constStrings(t *testing.T, dir string) map[string]string {
	t.Helper()

	// The directory is read and parsed file by file rather than through
	// go/parser's ParseDir: that helper cannot see build tags, so it
	// groups files into packages by name alone, and it is deprecated for
	// exactly that reason. Nothing here needs the grouping — every
	// non-test file in this ONE directory holds grammar, and a file that
	// stopped being parsed would silently shrink the marker set this
	// guard searches for, which is the failure that reads as a pass.
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading the topics package at %s: %v", dir, err)
	}
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", filepath.Join(dir, name), err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatalf("no non-test Go files under %s; the guard would derive no markers", dir)
	}

	type binding struct {
		name string
		expr ast.Expr
	}
	var bindings []binding
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						bindings = append(bindings, binding{name.Name, vs.Values[i]})
					}
				}
			}
		}
	}

	env := map[string]string{}
	// Each round resolves at least one more binding or none at all, so the
	// number of bindings bounds the rounds.
	for range bindings {
		progress := false
		for _, b := range bindings {
			if _, done := env[b.name]; done {
				continue
			}
			if v, ok := evalString(b.expr, env); ok {
				env[b.name] = v
				progress = true
			}
		}
		if !progress {
			break
		}
	}
	return env
}

func evalString(e ast.Expr, env map[string]string) (string, bool) {
	switch n := e.(type) {
	case *ast.BasicLit:
		if n.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(n.Value)
		return v, err == nil
	case *ast.Ident:
		v, ok := env[n.Name]
		return v, ok
	case *ast.ParenExpr:
		return evalString(n.X, env)
	case *ast.BinaryExpr:
		if n.Op != token.ADD {
			return "", false
		}
		l, ok := evalString(n.X, env)
		if !ok {
			return "", false
		}
		r, ok := evalString(n.Y, env)
		if !ok {
			return "", false
		}
		return l + r, true
	}
	return "", false
}

func shortPos(root, pos string) string {
	if rel, err := filepath.Rel(root, pos); err == nil {
		return rel
	}
	return pos
}
