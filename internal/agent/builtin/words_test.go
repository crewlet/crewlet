package builtin_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/tools/toolschema/toolschematest"
)

// wordyYet is each builtin with a text still over its bound. It only shrinks:
// one rewritten within both comes off it, and none is added.
var wordyYet = []string{
	"answer_executor", "artifact_mark_inbox", "ask_and_wait", "ask_to_deploy", "ask_to_merge",
	"ask_to_operate", "atlas_add_entry", "atlas_dispute", "atlas_record", "atlas_search", "call_meet",
	"cancel_followup", "code_checkout", "code_diff", "code_get_change", "code_get_repo",
	"code_list_changes", "code_list_repos", "code_log", "code_mark_inbox", "code_mark_viewed",
	"code_repo_readers", "code_resolve", "code_search", "code_status", "comment_on_artifact",
	"comment_on_page", "create_artifact", "create_artifact_folder", "finish_run", "fleet_health",
	"get_artifact", "get_company_brand", "hand_back_message", "list_artifact_comments",
	"list_artifacts", "list_followups", "list_runs", "lookup_colleague", "mark_chat_read",
	"move_artifact", "pause_seat", "publish_artifact", "read_channel", "read_session",
	"render_artifact", "review_delegated", "run_schedule", "schedule_followup", "search_knowledge",
	"set_artifact_schema", "set_channel_members", "ssh_operate", "ssh_read", "steer_turn",
	"trust_repository_config", "update_channel", "wait_for_browser", "wait_for_run",
	"write_artifact_data", "write_page",
}

// A BUILTIN'S OWN WORDS STAY SHORT, on every surface that serves it: each is in
// every request its reader makes, so a sentence nobody needs is paid for on
// every call the tool takes no part in (package tools, "What a tool's own
// words say").
//
// Mutation: put a paragraph in a tool or an argument, or leave a rewritten tool
// in the inventory, and this names it.
func TestEveryBuiltinsOwnWordsAreShort(t *testing.T) {
	t.Parallel()
	wordy := map[string]bool{}
	for where, tool := range everyTool(t) {
		over := toolschematest.Wordy(tool.description, tool.schema)
		if len(over) == 0 {
			continue
		}
		_, name, _ := strings.Cut(where, ":")
		wordy[name] = true
		if !slices.Contains(wordyYet, name) {
			t.Errorf("%s: %s", where, strings.Join(over, "; "))
		}
	}
	for _, name := range wordyYet {
		if !wordy[name] {
			t.Errorf("%s is within both bounds everywhere: take it off the inventory", name)
		}
	}
}

// EVERY `asks` READS AS ONE TEXT: that an agent must give it, then whom true and
// false each wake. Each surface words its own ends of a shared sentence, so ends
// written for another join garble what a model reads.
//
// Mutation: begin a surface's words with a capital, or end them with a full
// stop, and this quotes the text.
func TestEverySurfacesAsksReadsAsOneText(t *testing.T) {
	t.Parallel()
	reads := regexp.MustCompile(`^Required of an agent: [^.]+\. true[ ,][^.]*wakes [^.]+\. false, [^.]*wakes [^.]+\.$`)
	var read int
	for where, tool := range everyTool(t) {
		properties, _ := tool.schema["properties"].(map[string]any)
		asks, ok := properties["asks"].(map[string]any)
		if !ok {
			continue
		}
		read++
		if said, _ := asks["description"].(string); !reads.MatchString(said) {
			t.Errorf("%s: `asks` reads %q", where, said)
		}
	}
	if read == 0 {
		t.Fatal("no tool takes `asks`")
	}
}
