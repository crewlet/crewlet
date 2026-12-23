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

// parserMethod is a notification parser's one method, as every source spells it.
var parserMethod = regexp.MustCompile(`(?s)\) Parse\([^{]*\[\]notify\.Routed, error\) \{`)

// EVERY SOURCE SAYS WHETHER ITS WAKES CAN BE COMMENTS. Only a declared comment
// reaches a run about whose work it is ([types.ExternalNotification.Comment]),
// so a source that forgets its declaration has its comments run beside the work
// they are about, and one that declares its events hands a run words that do not
// say what happened. Which of its wakes are comments each source's own parser
// test holds.
//
// Mutation: drop a source's declaration, add one to a source of events, or add a
// parser this list does not name, and this goes red.
func TestEverySourceSaysWhetherItsWakesCanBeComments(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"artifactsdomain": true, "chatlet": true, "confluence": true, "doclet": true, "github": true,
		"gitlab": true, "gitlet": true, "jira": true, "slack": true, "worklet": true,
		// EVENTS ALONE, whoever wrote what they quote.
		"accessreview": false, "alarmwake": false, "atlaswake": false, "datadog": false,
	}
	parses, declares := map[string]bool{}, map[string]bool{}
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
		declares[pkg] = declares[pkg] || strings.Contains(string(source), "notify.Commented(") ||
			strings.Contains(string(source), "&types.NotificationComment{}")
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
}
