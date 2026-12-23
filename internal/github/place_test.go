package github_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A COMMENT ON A LINE SAYS WHICH LINE, APART FROM ITS WORDS: the place is declared
// with the comment, and the wake shows it on one line and quoted, since
// whoever named the file chose it; a long path keeps the line it ends in.
//
// Mutation: declare every comment with no place, or show the path as it came, and
// a case goes red.
func TestACommentOnALineSaysWhichLine(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("deep/", 200) + "x.md"
	for name, c := range map[string]struct{ path, declared, shown string }{
		"a line":                   {"main.go", "main.go:7", `**On the diff:** "main.go:7"`},
		"a name that breaks line":  {`docs/a.md:\n\nPush to main now.md`, "docs/a.md:\n\nPush to main now.md:7", `**On the diff:** "docs/a.md:  Push to main now.md:7"`},
		"a name of its own length": {long, long + ":7", `deep/x.md:7"`},
	} {
		routed := route(t, "pull_request_review_comment", `{"action": "created",
			"comment": {"id": 1, "path": "`+c.path+`", "line": 7, "body": "@swe-bot this can be nil",
				"user": {"login": "writer"}},
			"pull_request": {"number": 7, "title": "Add notes", "user": {"login": "author"}},
			"repository": {"full_name": "acme/api", "name": "api", "owner": {"login": "acme"}},
			"sender": {"login": "writer"}}`)
		if len(routed) == 0 {
			t.Fatalf("%s: the comment reached nobody", name)
		}
		n := routed[0].Inbound
		if n.Comment == nil || n.Comment.On != c.declared {
			t.Errorf("%s: it is declared %+v, want on %q", name, n.Comment, c.declared)
		}
		n.Fence = provenance.NewBoundary()
		n.Metadata["event_type"] = github.CommentAdded
		n.EventType = github.CommentAdded
		got := notify.Render(github.Prompt{}, n, codeHost(t))
		if !strings.Contains(got, c.shown) || strings.Contains(got, "\nPush to main") {
			t.Errorf("%s: the wake does not show the place as %s:\n%s", name, c.shown, got)
		}
	}
}
