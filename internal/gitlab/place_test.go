package gitlab_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A NOTE ON A LINE SAYS WHICH LINE, as GitLab's documentation has the hook carry
// it: `position` in the shape of its Discussions API, and a commit's file in
// `st_diff`. One on a diff whose place the hook does not carry is said to be, and
// a note on the item as a whole names none. What else a hook holds under those
// names, an issue's rank, costs no delivery.
//
// Mutation: read no position, say nothing of a line not named, or fail the hook on a
// position that is no place, and a case goes red.
func TestANoteOnALineSaysWhichLine(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		place    string
		on       string
		unplaced bool
		shown    string
	}{
		// docs.gitlab.com, "Discussions API": a diff note's position.
		"a line": {`"type": "DiffNote", "position": {"base_sha": "b5d6e7b1", "start_sha": "7c9c2ead",
			"head_sha": "4803c71e", "old_path": "package.json", "new_path": "package.json",
			"position_type": "text", "old_line": 27, "new_line": 27}`, "package.json:27", false,
			`**On the diff:** "package.json:27"`},
		"a removed line": {`"type": "DiffNote", "position": {"old_path": "a.go", "new_path": "b.go",
			"position_type": "text", "old_line": 3, "new_line": null}`, "a.go:3, before the change", false,
			`**On the diff:** "a.go:3, before the change"`},
		// docs.gitlab.com, "Webhook events": a note on a commit.
		"a commit's file": {`"line_code": "bec9703f7a456cd2b4ab5fb3220ae016e3e394e3_0_1",
			"st_diff": {"new_path": "six", "old_path": "six"}`, "six", true, `**On the diff:** "six", on one line, which GitLab's event does not name`},
		"a file as a whole": {`"type": "DiffNote", "position": {"old_path": "a.go", "new_path": "a.go",
			"position_type": "file"}`, "a.go", false, `**On the diff:** "a.go"` + "\n"},
		"a line it does not name": {`"type": "DiffNote", "position": null, "line_code": null, "st_diff": null`, "",
			true, "GitLab's event does not name"},
		"the item as a whole": {`"type": null, "position": null, "line_code": null, "st_diff": null`, "", false, ""},
		"a rank":              {`"position": 0`, "", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var body map[string]any
			if err := json.Unmarshal([]byte(`{"object_kind": "note", "user": {"username": "`+agentLead+`"},
				"project": {"id": 5, "path_with_namespace": "nimbus/api"},
				"object_attributes": {"action": "create", "noteable_type": "MergeRequest",
					"note": "@`+agentSWE+` this can be nil", `+c.place+`},
				"merge_request": {"iid": 42, "title": "Add notes", "position": 0}}`), &body); err != nil {
				t.Fatal(err)
			}
			reg := registry(t)
			routed := parse(t, parser(nil), hook("note", body), reg)
			if len(routed) == 0 {
				t.Fatal("the note reached nobody")
			}
			n := routed[0].Inbound
			if n.Comment == nil || n.Comment.On != c.on || n.Comment.Unplaced != c.unplaced {
				t.Errorf("it is declared %+v, want on %q, unnamed %v", n.Comment, c.on, c.unplaced)
			}
			n.Fence = provenance.NewBoundary()
			got := notify.Render(gitlab.Prompt{}, n, reg)
			if !strings.Contains(got, c.shown) || c.shown == "" && strings.Contains(got, "On the diff") {
				t.Errorf("the wake does not show the place as %q:\n%s", c.shown, got)
			}
		})
	}
}
