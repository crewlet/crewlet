package notify_test

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// parserMethod is a notification parser's one method, as every source spells it: a connected
// module's is this package's own.
var parserMethod = regexp.MustCompile(`(?s)\) Parse\([^{]*\[\](notify\.)?Routed, error\) \{`)

// commentDeclared is a source declaring a comment, and eventStated one stating what
// happened, on a commit or on none.
var (
	commentDeclared = regexp.MustCompile(`(notify\.|= )Commented\(|&types\.NotificationComment\{\}`)
	eventStated     = regexp.MustCompile(`(notify\.|= )Happening(At)?\(`)
)

// EVERY SOURCE SAYS WHETHER ITS WAKES CAN BE COMMENTS, AND WHETHER IT STATES ITS
// EVENTS. Only a declared comment ([types.ExternalNotification.Comment]) or a
// stated event ([types.ExternalNotification.Happened]) reaches a run about whose
// work it is, so a source that forgets has its wakes run beside the work they
// are about, and one that declares its events comments hands a run words that do
// not say what happened. Which wake is which each source's own test holds.
//
// Mutation: drop a source's declaration or its statement, add one to a source of
// events alone, or add a parser this list does not name, and this goes red.
func TestEverySourceSaysWhatARunIsToldOfItsWakes(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"artifactsdomain": true, "chatlet": true, "confluence": true, "doclet": true,
		"gitlet": true, "jira": true, "worklet": true,
		// EVERY CONNECTED MODULE'S, by what its file says of each event.
		"notify": true,
		// EVENTS ALONE, whoever wrote what they quote.
		"accessreview": false, "alarmwake": false, "atlaswake": false,
		// AN EMAIL IS READ BY NO RUN UNDER WAY: it waits for that of its own thread.
		"emailwake": false,
	}
	parses, declares, states := map[string]bool{}, map[string]bool{}, map[string]bool{}
	root := filepath.Join(sourcetree.Root(t), "internal")
	if err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		pkg := filepath.Base(filepath.Dir(path))
		parses[pkg] = parses[pkg] || parserMethod.Match(source)
		declares[pkg] = declares[pkg] || commentDeclared.Match(source)
		if eventStated.Match(source) {
			states[pkg] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for pkg, is := range parses {
		if is {
			got[pkg] = declares[pkg]
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the sources declare comments as %v, want %v", got, want)
	}
	// A CHAT'S WAKES ARE ALL MESSAGES, and an access review and an atlas drift
	// each ask for work, which their parsers say.
	// WHAT IS NO SOURCE'S IS LEFT OUT: the engine says what none stated of a message
	// one run gives another.
	maps.DeleteFunc(states, func(pkg string, _ bool) bool { return !parses[pkg] })
	stating := map[string]bool{"alarmwake": true, "artifactsdomain": true, "confluence": true,
		"doclet": true, "gitlet": true, "jira": true, "notify": true, "worklet": true}
	if !maps.Equal(states, stating) {
		t.Errorf("the sources that state their events are %v, want %v", states, stating)
	}
}
