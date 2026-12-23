package executor

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// museRulesRecord is what Muse Code 1.4.25 and 1.5.4 keep of a request that
// loaded a rules file, its other messages left out and its texts cut.
const museRulesRecord = `{"payload":{"event":{"run_context_messages":[{"id":"rules_file","lifecycle":"session_start",` +
	`"order":100,"role":"developer","rules_authorization_blocks":[{"canonical_order":0,` +
	`"content_digest":"sha256:e8ccaf23b02684868ef122b54b46e921a197c20446a16b6e0584db823b461418","scope":"user",` +
	`"source_kind":"native","text_byte_end":387,"text_byte_start":241,"trust_admitted":true,` +
	`"workspace_scope_digest":"sha256:3441580fd3d5fb5f2482ef7b4cf7cd92654b9ecd3493461fb2aea7bda01e9fa1"}],` +
	`"source":"rules_file","text":"standing rules"}],"type":"model_request_configured"}},"payload_type":"runtime.session"}`

// WHAT A HARNESS READS BACK IS KEPT AS IT WROTE IT, however its fields are
// named: Muse Code refuses to resume a session whose rules' blocks are gone,
// and Kimi Code answers that its to-do list is empty.
//
// Mutation: drop a runner's ownFields, or have takeScrubber pass over them, and
// its record goes red.
func TestAHarnessReadsItsOwnFieldsBackFromAKeptSession(t *testing.T) {
	t.Parallel()
	opened := ""
	for line := range bytes.Lines(museFixture(t, "hooks.session.jsonl")) {
		if bytes.Contains(line, []byte("credential_backend")) {
			opened = string(line)
		}
	}
	for _, tc := range []struct {
		names   string
		harness carrier
		record  string
	}{
		{"the kind of sign-in its requests used", ClaudeCode{}, `{"type":"api-request-route","provider":"anthropic",` +
			`"credential":"key","sessionId":"5e55100a-0000-4000-8000-000000000101"}` + "\n"},
		{"the answers its workflow already has", ClaudeCode{}, `{"type":"result",` +
			`"key":"v2:3441580fd3d5fb5f2482ef7b4cf7cd92654b9ecd3493461fb2aea7bda01e9fa1","agentId":"a377eec218330ee23",` +
			`"result":"done","toolsUsed":[],"sessionId":"5e55100a-0000-4000-8000-000000000101"}` + "\n"},
		{"its to-do list and its goal", Kimi{}, string(kimiFixture(t, "2.7.2", "plans/wire-plan-records.jsonl"))},
		{"the rules it admitted", Muse{}, museRulesRecord + "\n"},
		{"where it keeps its sign-in", Muse{}, opened},
	} {
		if tc.record == "" {
			t.Errorf("%T: no recorded line says %s", tc.harness, tc.names)
		}
		if kept := keptLines(t, tc.record, takeScrubber(tc.harness, nil)); kept != tc.record {
			t.Errorf("%T wrote %s, and it was kept as\n%s\nfrom\n%s", tc.harness, tc.names, kept, tc.record)
		}
	}
}

// A HARNESS'S OWN FIELD HIDES NO CREDENTIAL: the names are free where that
// harness writes them and nowhere else, and what is in one is still taken by
// value, by shape and by the names below it.
//
// Mutation: read a record's field at any depth, in a list or in a document;
// free what stands below one; free one below a credential's key; or free one
// harness's in another's session, and a case goes red.
func TestAHarnessesOwnFieldHidesNoCredential(t *testing.T) {
	t.Parallel()
	const handed, secret = "opaque-handed-value", "opaque-but-keyed"
	for _, tc := range []struct {
		where   string
		harness carrier
		record  string
	}{
		{"in a tool's arguments", Kimi{}, `{"type":"context.append_message","message":{"args":{"key":"` + secret + `"}}}`},
		{"in a tool's arguments", ClaudeCode{}, `{"type":"assistant","message":{"input":{"credential":"` + secret + `"}}}`},
		{"in what a workflow's agent answered", ClaudeCode{}, `{"key":"v2:3441580f","result":{"key":"` + secret + `"}}`},
		{"in a line that is a list", Kimi{}, `[{"key":"` + secret + `"}]`},
		{"beside its own field", Kimi{}, `{"key":"todo","value":[{"password":"` + secret + `"}],"token":"` + secret + `"}`},
		{"below its own field", Kimi{}, `{"key":{"token":"` + secret + `"}}`},
		{"below its own field", Muse{}, `{"rules_authorization_blocks":[{"scope":"user","api_key":"` + secret + `"}]}`},
		{"above its own field", Muse{}, `{"secret":{"credential_backend":"` + secret + `"}}`},
		{"in a name like its own", Muse{}, `{"authorization":"` + secret + `","rules_authorization_blocks_":"` + secret + `"}`},
		{"in its own field, by value", ClaudeCode{}, `{"credential":"` + handed + `"}`},
		{"in its own field, by shape", ClaudeCode{}, `{"credential":"` + shapedKey + `"}`},
		{"in a harness's that has none", Codex{}, `{"credential":"` + secret + `","key":"` + secret +
			`","credential_backend":"` + secret + `"}`},
	} {
		kept := keptLines(t, tc.record, takeScrubber(tc.harness, []string{handed}))
		for _, held := range []string{handed, secret, shapedKey} {
			if strings.Contains(kept, held) {
				t.Errorf("%T kept a credential %s: %s", tc.harness, tc.where, kept)
			}
		}
	}
	var document bytes.Buffer
	if err := rewriteDocument(&document, strings.NewReader(`{"key":"`+secret+`"}`), takeScrubber(Kimi{}, nil), pieceGate{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(document.String(), secret) {
		t.Errorf("a document, which a tool may have written, kept its key: %s", document.String())
	}
}

// A FIELD IS DECLARED BECAUSE THE SCRUB WOULD TAKE IT, and none is a password's
// or, at any depth, a short word a tool's arguments use too.
//
// Mutation: declare `sessionId`, `password`, or `key` at any depth.
func TestEveryOwnFieldIsNamedAsACredentialsIs(t *testing.T) {
	t.Parallel()
	declared := 0
	for _, h := range Registered() {
		named, ok := h.(ownFieldsNamer)
		if !ok {
			continue
		}
		own := named.ownFields()
		for _, name := range slices.Concat(own.anywhere, own.record) {
			declared++
			switch {
			case !credentialKey(name):
				t.Errorf("%s declares %q, which no scrub takes out", h.Name(), name)
			case redact.NamesPassword(name):
				t.Errorf("%s declares %q, a password's name", h.Name(), name)
			case slices.Contains(wholeCredentialKeys, name) && slices.Contains(own.anywhere, name):
				t.Errorf("%s declares %q at any depth, where a tool's arguments name a credential so", h.Name(), name)
			}
		}
	}
	if declared == 0 {
		t.Error("no harness registered declares a field of its own")
	}
}
