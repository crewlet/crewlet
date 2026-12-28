package topics_test

import (
	"sort"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// everyLogPrefix is every state log's subject prefix, held to the package's own
// constants by [TestEveryLogPrefixIsEveryStateLog].
func everyLogPrefix() []string {
	return []string{
		topics.TrackerLogPrefix,
		topics.PagesLogPrefix,
		topics.IamLogPrefix,
		topics.UsageLogPrefix,
		topics.ArtifactsLogPrefix,
		topics.ArtifactDataLogPrefix,
		topics.AssistantLogPrefix,
		topics.ChatLogPrefix,
		topics.ExecutorLogPrefix,
		topics.CodeLogPrefix,
		topics.AccessLogPrefix,
		topics.AtlasLogPrefix,
		topics.AdvisorLogPrefix,
		topics.EmailLogPrefix,
	}
}

// THE LIST OF LOGS IS THE PACKAGE'S OWN, DERIVED RATHER THAN REMEMBERED.
//
// Every case that refuses one log's records on another reads its neighbours
// off [everyLogPrefix], so each is only as complete as that list — and a list
// nobody checks is how a new log reaches the broker with its neighbours' parsers
// never asked about it. A state log is the one shape of constants here a stream
// is created from: a <name>Stream, a <name>Prefix, and a <name>Wildcard that is
// exactly that prefix and ".>". Read from the source, an eleventh log is on the
// list the day its constants are, or this fails naming it.
func TestEveryLogPrefixIsEveryStateLog(t *testing.T) {
	t.Parallel()
	values := sourcetree.StringConstants(t, ".")
	declared := map[string]bool{}
	for name, wildcard := range values {
		base, ok := strings.CutSuffix(name, "Wildcard")
		if !ok {
			continue
		}
		prefix, hasPrefix := values[base+"Prefix"]
		_, hasStream := values[base+"Stream"]
		if hasPrefix && hasStream && wildcard == prefix+".>" {
			declared[prefix] = true
		}
	}
	if len(declared) == 0 {
		t.Fatal("derived no state log from the package's constants, so the " +
			"comparison below would hold the list to nothing")
	}
	listed := map[string]bool{}
	for _, prefix := range everyLogPrefix() {
		listed[prefix] = true
	}
	var missing, extra []string
	for prefix := range declared {
		if !listed[prefix] {
			missing = append(missing, prefix)
		}
	}
	for prefix := range listed {
		if !declared[prefix] {
			extra = append(extra, prefix)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	for _, prefix := range missing {
		t.Errorf("the log under %q is declared in this package and is not on "+
			"everyLogPrefix, so no other log's parser is asked to refuse its "+
			"records", prefix)
	}
	for _, prefix := range extra {
		t.Errorf("everyLogPrefix lists %q, which no Stream/Prefix/Wildcard "+
			"triple here declares", prefix)
	}
}

// A RECORD'S SUBJECT ROUND-TRIPS ON EVERY LOG, AND IS READ BY NO OTHER.
//
// The builder is what a publisher writes and the parser is what the wake filter
// and the applier's dispatch read a kind out of. The second half matters as
// much as the first: a parser that matched on a looser prefix would dispatch
// one domain's record as another's.
func TestALogSubjectRoundTripsOnItsOwnLogAndOnNoOther(t *testing.T) {
	t.Parallel()
	prefixes := everyLogPrefix()
	for i, prefix := range prefixes {
		if prefix == "" {
			t.Fatalf("prefix %d is empty: the grammar refused a log this case "+
				"needs, so every assertion below would be about nothing", i)
		}
		for _, tc := range []struct{ kind, id string }{
			{"task", "b1b2b3b4-0000-4000-8000-000000000001"},
			{"alias", "ENG-142.2"},
			{"barrier", ""},
		} {
			subject := topics.LogSubject(prefix, tc.kind, tc.id)
			kind, id, ok := topics.LogPath(prefix, subject)
			if !ok || kind != tc.kind || id != tc.id {
				t.Errorf("%q under %q parses back as (%q, %q, %v), want (%q, %q)",
					subject, prefix, kind, id, ok, tc.kind, tc.id)
			}
			for j, other := range prefixes {
				if j == i {
					continue
				}
				if kind, id, ok := topics.LogPath(other, subject); ok {
					t.Errorf("%q, built on %q, is read by the log under %q as "+
						"(%q, %q)", subject, prefix, other, kind, id)
				}
			}
		}
	}
}

// THE LOGS' OWN BUILDERS ARE THIS GRAMMAR OVER THEIR PREFIXES, BYTE FOR BYTE.
//
// A running fleet's anchors are keyed by these subjects and its streams hold
// records under them, so the prefix-relative grammar must name every subject
// exactly as the domain's own builder always has.
func TestTheLogsBuildersAreThePrefixRelativeGrammar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, id string }{
		{"task", "b1b2b3b4-0000-4000-8000-000000000001"},
		{"revision", "b1b2b3b4-0000-4000-8000-000000000001.7"},
		{"barrier", ""},
		{"", "orphan"},
		{"two.words", "x"},
	} {
		if got, want := topics.TrackerLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.TrackerLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the tracker names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.PagesLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.PagesLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the pages log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.CodeLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.CodeLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the code log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.IamLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.IamLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the identity log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.ArtifactsLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.ArtifactsLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the artifacts log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.ArtifactDataLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.ArtifactDataLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the datastore log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.AssistantLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.AssistantLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the assistant log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.ChatLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.ChatLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the chat log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.AccessLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.AccessLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the access log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.AtlasLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.AtlasLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the atlas log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.AdvisorLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.AdvisorLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the advisor log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.EmailLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.EmailLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the email log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
		if got, want := topics.ExecutorLogSubject(tc.kind, tc.id),
			topics.LogSubject(topics.ExecutorLogPrefix, tc.kind, tc.id); got != want {
			t.Errorf("the executor log names (%q, %q) %q and the grammar %q", tc.kind, tc.id, got, want)
		}
	}
}

// WHAT THE GRAMMAR CANNOT RECOVER IT DOES NOT BUILD.
//
// No prefix is the grammar's "no such stream", so a subject under it would be a
// path in no log's space. A kind holding a dot would parse back as a shorter
// kind and an id nobody wrote, so the inverse would name another object. Each
// is refused rather than built.
func TestALogSubjectRefusesWhatItsInverseCouldNotRecover(t *testing.T) {
	t.Parallel()
	prefix := topics.TrackerLogPrefix
	for _, tc := range []struct{ name, prefix, kind, id string }{
		{"no prefix", "", "task", "x"},
		{"no kind", prefix, "", "x"},
		{"a dotted kind", prefix, "task.shadow", "x"},
	} {
		if got := topics.LogSubject(tc.prefix, tc.kind, tc.id); got != "" {
			t.Errorf("%s: built %q", tc.name, got)
		}
	}
	for _, subject := range []string{
		"",
		prefix,
		prefix + ".",
		prefix + ".task.",
		// A prefix that shares the tracker's head is another log's.
		"crewlet.tracker.logs.task.x",
		topics.PagesLogPrefix + ".task.x",
		topics.CodeLogPrefix + ".task.x",
	} {
		if kind, id, ok := topics.LogPath(prefix, subject); ok {
			t.Errorf("%q was read under %q as (%q, %q)", subject, prefix, kind, id)
		}
	}
	if kind, id, ok := topics.LogPath("", "task.x"); ok {
		t.Errorf("a subject was read under no prefix as (%q, %q)", kind, id)
	}
}

// EACH STATE LOG IS NAMED AS IT HAS ALWAYS BEEN.
//
// A stream's name, its subjects' prefix and the wildcard it is created over
// are durable in every place a fleet keys on them — the stream on the broker,
// every node's durable consumer, the checkpoint and anchor rows, a hold, a
// backup's points — and each domain declares its stream from these constants.
// Pinned against LITERALS, because a constant held only to another constant
// moves with it: a rename here provisions a second, empty stream beside the
// real one and reads a company with nothing in it.
func TestEachStateLogIsNamedAsItAlwaysHasBeen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		log                      string
		stream, prefix, wildcard string
		wantStream, wantPrefix   string
	}{
		{"tracker", topics.TrackerLogStream, topics.TrackerLogPrefix, topics.TrackerLogWildcard,
			"CREWLET_TRACKER_LOG", "crewlet.tracker.log"},
		{"pages", topics.PagesLogStream, topics.PagesLogPrefix, topics.PagesLogWildcard,
			"CREWLET_PAGES_LOG", "crewlet.pages.log"},
		{"iam", topics.IamLogStream, topics.IamLogPrefix, topics.IamLogWildcard,
			"CREWLET_IAM_LOG", "crewlet.iam.log"},
		{"usage", topics.UsageLogStream, topics.UsageLogPrefix, topics.UsageLogWildcard,
			"CREWLET_USAGE_LOG", "crewlet.usage.log"},
		{"artifacts", topics.ArtifactsLogStream, topics.ArtifactsLogPrefix, topics.ArtifactsLogWildcard,
			"CREWLET_ARTIFACTS_LOG", "crewlet.artifacts.log"},
		{"artifactdata", topics.ArtifactDataLogStream, topics.ArtifactDataLogPrefix,
			topics.ArtifactDataLogWildcard, "CREWLET_ARTIFACT_DATA_LOG", "crewlet.artifactdata.log"},
		{"assistant", topics.AssistantLogStream, topics.AssistantLogPrefix,
			topics.AssistantLogWildcard, "CREWLET_ASSISTANT_LOG", "crewlet.assistant.log"},
		{"chat", topics.ChatLogStream, topics.ChatLogPrefix, topics.ChatLogWildcard,
			"CREWLET_CHAT_LOG", "crewlet.chat.log"},
		{"executor", topics.ExecutorLogStream, topics.ExecutorLogPrefix,
			topics.ExecutorLogWildcard, "CREWLET_EXECUTOR_LOG", "crewlet.executor.log"},
		{"access", topics.AccessLogStream, topics.AccessLogPrefix,
			topics.AccessLogWildcard, "CREWLET_ACCESS_LOG", "crewlet.access.log"},
		{"code", topics.CodeLogStream, topics.CodeLogPrefix, topics.CodeLogWildcard,
			"CREWLET_CODE_LOG", "crewlet.code.log"},
		{"email", topics.EmailLogStream, topics.EmailLogPrefix, topics.EmailLogWildcard,
			"CREWLET_EMAIL_LOG", "crewlet.email.log"},
	} {
		if tc.stream != tc.wantStream || tc.prefix != tc.wantPrefix ||
			tc.wildcard != tc.wantPrefix+".>" {
			t.Errorf("the %s log is (%q, %q, %q), and every fleet holds it as (%q, %q, %q)",
				tc.log, tc.stream, tc.prefix, tc.wildcard,
				tc.wantStream, tc.wantPrefix, tc.wantPrefix+".>")
		}
	}
}
