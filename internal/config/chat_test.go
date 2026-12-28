package config

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/module"
)

// slackBlock is the org-level Slack integration, which is how a company
// declares the vendor chat surface with no seat carrying an app.
const slackBlock = "integrations:\n  slack: {app_config_token: \"${SLACK_APP_CONFIG_TOKEN}\"}\n"

// THE THIRD AXIS DERIVES FROM THE VENDOR IT WOULD DUPLICATE, as the tracker
// and the knowledge base do.
//
// The signal is the BLOCK'S PRESENCE and nothing inside it, because every
// setting a chat block carries has a default: `slack: {}` says where a
// company's people are, and writing nothing says its seats need somewhere to
// talk.
//
// AND THE FIELD'S DESCRIPTION NAMES EVERY SOURCE: an editor shows it beside
// `chat.backend`, so a company whose only Slack declaration was the org-level
// block would derive `vendor` with nothing saying why. Each vendor row carries
// the words the description must contain.
func TestTheChatBackendDerivesFromTheVendorPresent(t *testing.T) {
	t.Parallel()
	backend, ok := reflect.TypeFor[Chat]().FieldByName("Backend")
	if !ok {
		t.Fatal("Chat has no Backend field")
	}
	desc := backend.Tag.Get("desc")
	for name, tc := range map[string]struct {
		doc  string
		want ChatBackend
		// names is what the field's description must say for this
		// source; empty on a row that derives nothing from a vendor.
		names string
	}{
		"a company that configures nothing talks natively": {
			"name: Acme\n", ChatChatlet, "",
		},
		"an org-level slack block is a vendor surface": {
			"name: Acme\n" + slackBlock, ChatVendor, "integrations.slack",
		},
		// A BLOCK WITH NOTHING IN IT STILL COUNTS, because the derivation
		// asks where this company's conversations live rather than what the
		// block tunes: switching such a company to Chatlet behind its
		// operator's back is how a team comes back to two histories.
		"a slack block with nothing in it is a vendor surface": {
			"name: Acme\nintegrations:\n  slack: {}\n", ChatVendor, "integrations.slack",
		},
		// SLACK IS THE ONE THAT HIDES. Every agent's credentials are on its
		// seat, so a company with seven Slack apps and no
		// `integrations.slack` is a vendor company, and asking the block
		// alone would derive Chatlet for it.
		"a seat's own slack app is a vendor surface with no org block at all": {
			"name: Acme\nroles:\n  - name: CEO\n    integrations:\n" +
				"      slack: {enabled: true, bot_token: \"${T}\", signing_secret: \"${S}\"}\n",
			ChatVendor, "the seats' Slack apps",
		},
		"a seat's slack app inside a unit counts too": {
			"name: Acme\nunits:\n  - name: Core\n    channel: core\n    roles:\n" +
				"      - name: CTO\n        integrations:\n" +
				"          slack: {enabled: true, bot_token: \"${T}\", signing_secret: \"${S}\"}\n",
			ChatVendor, "the seats' Slack apps",
		},
		"a named backend wins over the derivation": {
			"name: Acme\nchat: {backend: none}\n" + slackBlock, ChatNone, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := mustCompany(t, tc.doc)
			if got := cfg.ChatBackendFor(); got != tc.want {
				t.Errorf("chat = %q, want %q", got, tc.want)
			}
			if tc.names != "" && !strings.Contains(desc, tc.names) {
				t.Errorf("chat.backend's description does not name %q, which "+
					"this company derives `vendor` from: %q", tc.names, desc)
			}
		})
	}
}

// THE VENDOR CHAT SURFACES ARE ONE STATEMENT, and every reader of them agrees.
//
// Which backend a company derives, whether it declares a surface, the name a
// client is told and the path a refusal names all read [chatVendors]. They
// were a list of names beside a function that tested the same blocks by hand,
// and a vendor added to one would have had the viewer answer `vendor` naming
// nobody, or name a surface the backend decision never counted. So each
// vendor, declared ALONE, must be all four things at once.
func TestEveryVendorChatSurfaceIsReadFromOneStatement(t *testing.T) {
	t.Parallel()
	// HOW A COMPANY DECLARES EACH, written out by hand: a vendor added to the
	// table with no document here fails rather than passing over a company
	// that declares nothing.
	declaring := map[string]string{
		"slack": "name: Acme\n" + slackBlock,
	}
	if len(chatVendors) != len(declaring) {
		t.Errorf("%d chat vendors and %d declaring documents: a vendor was "+
			"added to one and not the other", len(chatVendors), len(declaring))
	}
	for _, vendor := range chatVendors {
		t.Run(vendor.name, func(t *testing.T) {
			t.Parallel()
			doc, ok := declaring[vendor.name]
			if !ok {
				t.Fatalf("no document in this test declares the chat vendor %q",
					vendor.name)
			}
			cfg := mustCompany(t, doc)
			if got := cfg.ChatBackendFor(); got != ChatVendor {
				t.Errorf("a company declaring only %s derives chat %q, want %q",
					vendor.name, got, ChatVendor)
			}
			if !cfg.DeclaresIntegration(vendor.name) {
				t.Errorf("a company declaring only %s does not declare it", vendor.name)
			}
			if got, on := cfg.VendorChat(); !on || got != (VendorChat{Name: vendor.name, Title: vendor.title}) {
				t.Errorf("a company declaring only %s names its chat %+v, %v",
					vendor.name, got, on)
			}
			// AND CHATLET BESIDE IT IS REFUSED BY THE PATH IT WAS
			// DECLARED AT, which is what an author has to delete.
			path := vendor.declaredAt(cfg).String()
			if path == "" {
				t.Fatalf("%s declares no path on a company that declares it", vendor.name)
			}
			cfg.Chat.Backend = ChatChatlet
			if err := cfg.validateChat(); err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("Chatlet beside %s: %v, want a refusal naming %s",
					vendor.name, err, path)
			}
		})
	}
	// A COMPANY ON ITS OWN CHAT, OR ON NONE, names no vendor's, whatever it
	// declares: what is asked is where the company talks.
	for _, doc := range []string{"name: Acme\n", "name: Acme\nchat: {backend: none}\n" + slackBlock} {
		if got, on := mustCompany(t, doc).VendorChat(); on || got != (VendorChat{}) {
			t.Errorf("a company on no vendor's chat names %+v, %v:\n%s", got, on, doc)
		}
	}
}

// EACH REFUSAL NAMES THE FIELD AN AUTHOR HAS TO EDIT. A conflict reported
// without a path is one an operator searches their file for by guessing.
func TestTheChatAxisRefusesWhatItCannotResolve(t *testing.T) {
	t.Parallel()

	// A BACKEND BESIDE ITS VENDOR IS THE MIRROR THE DOCTRINE FORBIDS, and
	// chat is where it cannot be repaired afterwards: a person replied in
	// one surface and the agents are reading the other.
	t.Run("Chatlet beside a vendor chat surface is refused", func(t *testing.T) {
		t.Parallel()
		err := rejects(t, "name: Acme\nchat: {backend: chatlet}\n"+slackBlock,
			"chat.backend")
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("want ErrConflict, got %v", err)
		}
		for _, want := range []string{"integrations.slack", "Remove one"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal = %q, want it to say %q", err, want)
			}
		}
		// AND A SEAT'S OWN SLACK APP IS A VENDOR SURFACE HERE TOO, named
		// where it was written: a refusal pointing at `integrations.slack`
		// would send an author to a block their document does not have.
		err = rejects(t, "name: Acme\nchat: {backend: chatlet}\nroles:\n"+
			"  - name: CEO\n    integrations:\n"+
			"      slack: {enabled: true, bot_token: \"${T}\", signing_secret: \"${S}\"}\n",
			"chat.backend")
		if !strings.Contains(err.Error(), "roles[0].integrations.slack") {
			t.Errorf("refusal = %q, want it to name the seat's own app", err)
		}
	})

	t.Run("a vendor backend with no vendor block is refused", func(t *testing.T) {
		t.Parallel()
		err := rejects(t, "name: Acme\nchat: {backend: vendor}\n", "chat.backend")
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("want ErrConflict, got %v", err)
		}
		if !strings.Contains(err.Error(), "integrations.slack") {
			t.Errorf("refusal = %q, want it to name a surface to add", err)
		}
	})

	// A CHATLET POLICY BLOCK ON A COMPANY THAT DOES NOT RUN CHATLET describes
	// nothing, and the failure it produces is silence: a horizon no message
	// this company holds will ever be measured against.
	t.Run("a Chatlet block on a vendor company is refused", func(t *testing.T) {
		t.Parallel()
		err := rejects(t, "name: Acme\nchat:\n  chatlet:\n    message_retention_days: 90\n"+
			slackBlock, "chat.chatlet")
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("want ErrConflict, got %v", err)
		}
		// AGAINST THE DERIVED BACKEND, so the message says which one this
		// company actually runs rather than "" for the field nobody wrote.
		if !strings.Contains(err.Error(), string(ChatVendor)) {
			t.Errorf("refusal = %q, want it to name the derived backend", err)
		}
	})

	t.Run("a backend outside the closed set is refused", func(t *testing.T) {
		t.Parallel()
		err := rejects(t, "name: Acme\nchat: {backend: slack}\n", "chat.backend")
		if !errors.Is(err, ErrShape) {
			t.Fatalf("want ErrShape, got %v", err)
		}
		// THE SET IS OFFERED, because "invalid value" leaves an author
		// guessing at exactly the moment they have already guessed once.
		if want := `must be one of "chatlet", "vendor" or "none"`; !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %q, want it to offer the backends as %s", err, want)
		}
	})

	// AND A CHATLET BLOCK ON A CHATLET COMPANY IS ORDINARY, including on the
	// company that named no backend at all — refusing the default
	// configuration would be the opposite of the intent.
	t.Run("a Chatlet block on a company that named nothing is accepted", func(t *testing.T) {
		t.Parallel()
		cfg := mustCompany(t, "name: Acme\nchat:\n  chatlet:\n"+
			"    default_channel_private: true\n")
		if got := cfg.ChatBackendFor(); got != ChatChatlet {
			t.Errorf("chat = %q, want chatlet", got)
		}
		if !cfg.Chat.Chatlet.DefaultPrivate() {
			t.Error("the block's own setting was not read")
		}
	})
}

// THE CHAT AXIS SPEAKS IN SHORT SENTENCES, and so do Worklet's and Doclet's
// rules it was copied from. Each refusal and warning says
// what is wrong and what to set; the rationale a reader cannot act on, the
// em dash that carried it and the capitals that shouted it are what the
// rewrite of this package's other messages took out, and these are held to
// the same: no em dash, no semicolon gluing a second clause on, and no word
// in capitals outside a `code span`, a quoted value or a named acronym. Each
// rule is driven by its own failing document and read at its own path, so a
// message nobody produces cannot pass by being absent. Mutation: an em dash
// back in the retention range, or "ONE unit" back in the shared-room
// refusal, is red.
func TestTheChatAxisRefusesInShortSentences(t *testing.T) {
	t.Parallel()
	const (
		jira       = "integrations:\n  jira: {url: \"https://acme.example.com\", token: t, webhook_secret: s}\n"
		confluence = "integrations:\n  confluence: {url: \"https://wiki.example.com\", token: t, webhook_secret: s}\n"
		twoTeams   = "name: Acme\nunits:\n  - name: Alpha\n    channel: eng\n    roles:\n" +
			"      - name: Ann\n  - name: Beta\n    channel: eng\n    roles:\n      - name: Bob\n"
	)
	refusals := []struct{ name, doc, path string }{
		{"a backend outside the set", "name: Acme\nchat: {backend: slack}\n", "chat.backend"},
		{"Chatlet beside a vendor", "name: Acme\nchat: {backend: chatlet}\n" + slackBlock, "chat.backend"},
		{"a vendor with no surface", "name: Acme\nchat: {backend: vendor}\n", "chat.backend"},
		{"a Chatlet block on a vendor company",
			"name: Acme\nchat:\n  chatlet:\n    message_retention_days: 90\n" + slackBlock, "chat.chatlet"},
		{"a retention out of range",
			"name: Acme\nchat:\n  chatlet:\n    message_retention_days: 3\n", "chat.chatlet.message_retention_days"},
		{"two units on one channel", twoTeams, "units[0].channel"},
		{"a channel that is not a name",
			"name: Acme\nunits:\n  - name: Eng\n    channel: \"#Eng\"\n    roles:\n      - name: Ann\n",
			"units[0].channel"},
		// The inbox's, Worklet's and Doclet's, which the chat axis's rules
		// were copied from and read alike
		{"an inbox retention out of range",
			"name: Acme\ninbox:\n  retention_days: 3\n", "inbox.retention_days"},
		{"Worklet beside jira", "name: Acme\ntracker: {backend: worklet}\n" + jira, "tracker.backend"},
		{"Doclet beside confluence",
			"name: Acme\nknowledge: {backend: doclet}\n" + confluence, "knowledge.backend"},
	}
	var said []struct{ name, message string }
	for _, tc := range refusals {
		_, err := ParseCompany([]byte(tc.doc))
		found := false
		for _, p := range Problems(err) {
			if p.Path == tc.path {
				found = true
				said = append(said, struct{ name, message string }{tc.name, p.Message})
			}
		}
		if !found {
			t.Errorf("%s: no problem at %s, so its words are not read: %v", tc.name, tc.path, err)
		}
	}
	if w := channelWarnings(mustCompany(t, "name: Acme\nunits:\n  - name: Eng\n"+
		"    roles:\n      - name: Ann\n")); len(w) == 1 {
		said = append(said, struct{ name, message string }{"no unit declares a channel", w[0].Message})
	} else {
		t.Errorf("a Chatlet company with no channel carries %d channel warnings, want 1", len(w))
	}
	_, err := ResolveNodeID(&Bootstrap{}, NewResolver(MapSource{NodeIDEnvVar: coord.OperatorBackupOwner}))
	if err == nil {
		t.Error("the operator's backup owner was taken as a node id")
	} else {
		said = append(said, struct{ name, message string }{"a reserved node id", err.Error()})
	}

	quoted := regexp.MustCompile("`[^`]*`|\"[^\"]*\"")
	capitals := regexp.MustCompile(`\b[A-Z]{3,}\b`)
	acronyms := map[string]bool{"API": true, "URL": true, "TTL": true, "JSON": true,
		"YAML": true, "HTTP": true, "HTTPS": true, "RFC": true, "TLS": true, "UTC": true,
		"CLI": true, "LLM": true, "MCP": true}
	for _, m := range said {
		if strings.Contains(m.message, "\u2014") || strings.Contains(m.message, ";") {
			t.Errorf("%s: %q glues a second clause on with a dash or a "+
				"semicolon: say it as its own short sentence", m.name, m.message)
		}
		for _, word := range capitals.FindAllString(quoted.ReplaceAllString(m.message, ""), -1) {
			if !acronyms[word] {
				t.Errorf("%s: %q shouts %q", m.name, m.message, word)
			}
		}
	}
}

// THREE SETTINGS, AND A PLAIN INT CARRIES TWO. Absent is the default horizon,
// 0 is no horizon at all, and a number is that number of days — so the one
// collapse this field must not make is absent onto 0 or 0 onto the default.
//
// The precedent is `providers.sandbox.default_pause_ttl_seconds`: read as a
// plain float64, every operator who wrote 0 ("never pause") would be silently
// mapped onto the 1800-second default and hold the paused boxes the setting
// exists to refuse. Here the same collapse deletes a company's chat
// history a year after somebody asked for it to be kept for ever.
func TestTheMessageHorizonTellsAbsentFromZeroFromANumber(t *testing.T) {
	t.Parallel()
	const year = DefaultMessageRetentionDays * 24 * time.Hour

	for name, tc := range map[string]struct {
		doc      string
		want     time.Duration
		bounded  bool
		declared bool
	}{
		"no chat block at all takes the default": {
			"name: Acme\n", year, true, false,
		},
		// A CHATLET BLOCK THAT SAYS NOTHING ABOUT THE HORIZON is still an
		// absent horizon: the field is three-valued on its own, not on
		// whether the block around it exists.
		"a Chatlet block that names other settings takes the default": {
			"name: Acme\nchat:\n  chatlet: {default_channel_private: true}\n", year, true, false,
		},
		"zero is for ever": {
			"name: Acme\nchat:\n  chatlet: {message_retention_days: 0}\n", 0, false, true,
		},
		"a number is that many days": {
			"name: Acme\nchat:\n  chatlet: {message_retention_days: 30}\n",
			30 * 24 * time.Hour, true, true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := mustCompany(t, tc.doc)
			// THE FIELD ITSELF IS THREE-VALUED, and the accessor's answer
			// is derived from it: a test that only read the duration would
			// pass against a plain int that defaulted zero away.
			declared := cfg.Chat.Chatlet != nil && cfg.Chat.Chatlet.MessageRetentionDays != nil
			if declared != tc.declared {
				t.Errorf("declared = %v, want %v", declared, tc.declared)
			}
			got, bounded := cfg.Chat.Chatlet.MessageRetention()
			if bounded != tc.bounded {
				t.Fatalf("bounded = %v, want %v", bounded, tc.bounded)
			}
			if bounded && got != tc.want {
				t.Errorf("retention = %v, want %v", got, tc.want)
			}
		})
	}

	// AND THE RANGE IS REFUSED AT BOTH ENDS, with 0 carved out of it: below
	// a month a decision taken while somebody was away is gone before they
	// read it, and past ten years the horizon is a rounding error against
	// never pruning — which is what 0 says plainly.
	for name, doc := range map[string]string{
		"a fortnight":   "name: Acme\nchat:\n  chatlet: {message_retention_days: 14}\n",
		"a century":     "name: Acme\nchat:\n  chatlet: {message_retention_days: 36500}\n",
		"a negative":    "name: Acme\nchat:\n  chatlet: {message_retention_days: -1}\n",
		"one day short": "name: Acme\nchat:\n  chatlet: {message_retention_days: 29}\n",
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			t.Parallel()
			err := rejects(t, doc, "chat.chatlet.message_retention_days")
			if !errors.Is(err, ErrOutOfRange) {
				t.Fatalf("want ErrOutOfRange, got %v", err)
			}
			// AND THE REFUSAL OFFERS THE OTHER SETTING, because an author
			// writing 36500 wants "for ever" and has no way to know the
			// field spells it 0.
			if !strings.Contains(err.Error(), "for ever") {
				t.Errorf("refusal = %q, want it to offer 0", err)
			}
			// THE RANGE ON THE FAULT IS THE DECLARED ONE, hole included,
			// so a screen words the refusal as its own check, and the rule
			// says it in a person's words too.
			for _, p := range Problems(err) {
				if p.Path != "chat.chatlet.message_retention_days" {
					continue
				}
				if p.Range == nil || !p.Range.OrZero || p.Range.Min != MinMessageRetentionDays ||
					p.Range.Max == nil || *p.Range.Max != MaxMessageRetentionDays {
					t.Errorf("the refusal carries the range %+v, want 0 or %d..%d",
						p.Range, MinMessageRetentionDays, MaxMessageRetentionDays)
				}
				if !strings.Contains(p.Said, "for ever") {
					t.Errorf("said = %q, want a person's words offering for ever", p.Said)
				}
			}
		})
	}
}

// THE MESSAGE HORIZON'S RANGE HAS A HOLE, and the one declaration says it:
// 0 is admitted (for ever) while 1 to 29 days is not, so the validator and
// the screen that checks a typed value read one rule, never a copy.
//
// Mutation: drop OrZero from the declaration and 0 is refused; drop the
// carve-out from Admits and 0 is refused too.
func TestTheMessageHorizonAdmitsZeroAndNothingElseBelowAMonth(t *testing.T) {
	t.Parallel()
	r, ok := RangeOf("chat.chatlet.message_retention_days")
	if !ok {
		t.Fatal("chat.chatlet.message_retention_days declares no range")
	}
	for v, want := range map[float64]bool{
		-1: false, 0: true, 1: false, 29: false, 30: true, 365: true, 3650: true, 3651: false,
	} {
		if got := r.Admits(v); got != want {
			t.Errorf("Admits(%v) = %v, want %v", v, got, want)
		}
		doc := fmt.Sprintf("name: Acme\nchat:\n  chatlet: {message_retention_days: %v}\n", v)
		_, err := ParseCompany([]byte(doc))
		if (err == nil) != want {
			t.Errorf("%v days: the validator says %v, and the range admits it: %v", v, err, want)
		}
	}
	if got := r.refusal(12); got != "must be 0 or between 30 and 3650, got 12" {
		t.Errorf("refusal = %q", got)
	}
}

// WHAT AN AGENT SHOWS WHILE IT WORKS IS THE COMPANY'S, on whichever chat it is:
// one setting read for the engine's own chat and a vendor's alike, and kept
// while the company has no chat at all, so a chat that is switched off or
// disconnected never makes the document it leaves behind refused.
//
// Mutation: refuse the settings where `chat.backend` is none, and the last
// company is refused.
func TestTheWorkingIndicatorIsTheCompanysOnWhicheverChatItIs(t *testing.T) {
	t.Parallel()
	for name, on := range map[string]string{
		"the engine's own chat": "  backend: chatlet\n",
		"a vendor's":            "  backend: vendor\n",
		"none":                  "  backend: none\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, status := range WorkingStatuses {
				doc := "name: Acme\nchat:\n" + on + "  typing_status: " + string(status) +
					"\n  status_phrases: {review: [\"is reading it over...\"]}\n"
				if strings.Contains(on, "vendor") {
					doc += slackBlock
				}
				cfg := mustCompany(t, doc)
				if got := cfg.Chat.Status(); got != status {
					t.Errorf("typing status = %q, want %q", got, status)
				}
				if got := cfg.Chat.StatusPhrases.Review; !reflect.DeepEqual(got, []string{"is reading it over..."}) {
					t.Errorf("review phrases = %q", got)
				}
			}
		})
	}
}

// AN AGENT SHOWS THAT IT IS WORKING UNLESS TOLD OTHERWISE. A turn takes
// minutes, and a reader who sees nothing cannot tell an agent working from one
// that is dead.
func TestAnAgentShowsThatItIsWorkingByDefault(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{"name: Acme\n", "name: Acme\nchat: {backend: chatlet}\n", "name: Acme\n" + slackBlock} {
		if got := mustCompany(t, doc).Chat.Status(); got != StatusAlways {
			t.Errorf("unset typing status = %q, want always:\n%s", got, doc)
		}
	}
}

// A TYPING STATUS OUTSIDE THE SET IS REFUSED, and the refusal names what is
// left. A misspelt one would otherwise degrade to the default, and the operator
// concludes the indicator is flaky. And `off` is not in the set: agents that
// think in silence for minutes are what the indicator exists to remove, so who
// finds it noisy is offered `addressed`.
func TestATypingStatusOutsideTheSetIsRefused(t *testing.T) {
	t.Parallel()
	for _, wrong := range []string{"alwyas", "off"} {
		err := rejects(t, "name: Acme\nchat: {typing_status: "+wrong+"}\n", "chat.typing_status")
		if !errors.Is(err, ErrUnknownValue) {
			t.Errorf("%s: want ErrUnknownValue, got %v", wrong, err)
		}
		for _, status := range WorkingStatuses {
			if !strings.Contains(err.Error(), string(status)) {
				t.Errorf("%s: the refusal does not offer %q: %v", wrong, status, err)
			}
		}
	}
}

// A UNIT'S CHANNEL IS AN ADDRESS, so it has a grammar — and the three things
// an author reaches for instead are exactly what it refuses: a rendering
// (`#eng`), a vendor id (`C_ENG`, refused for its capitals), and prose.
//
// The field shipped with no validation at all and one consumer, a line in a
// prompt, so anything typed here was passed to a model as text. Chatlet
// MINTS the room this names and hands the name back to a model to type into
// a tool call, which turns each of those into a channel nobody can address.
func TestAUnitChannelIsAnAddressWithAGrammar(t *testing.T) {
	t.Parallel()
	for name, channel := range map[string]string{
		"a plain name":               "engineering",
		"a hyphenated name":          "core-engineering",
		"digits":                     "team-42",
		"a name starting in a digit": "2fa-rollout",
		// THE UNDERSCORE IS EVERY VENDOR'S: a Slack company
		// whose real channel is `core_engineering` names it as written.
		"an underscore":   "core_engineering",
		"the longest one": strings.Repeat("e", 64),
	} {
		t.Run(name+" is accepted", func(t *testing.T) {
			t.Parallel()
			mustCompany(t, "name: Acme\nunits:\n  - name: Core\n    channel: "+
				channel+"\n    roles:\n      - name: CTO\n")
		})
	}

	for name, channel := range map[string]string{
		"a rendered mention":     "\"#engineering\"",
		"a slack id":             "C_ENG",
		"upper case":             "Engineering",
		"a leading underscore":   "_ops",
		"prose":                  "\"core engineering\"",
		"one character too long": strings.Repeat("e", 65),
		// A PADDED NAME IS REFUSED RATHER THAN TRIMMED, unlike the unit id
		// beside it: nothing trims a channel on its way into the
		// organization, so a trim here would mint a room whose name starts
		// with a space — and the published schema carries this same pattern
		// and cannot trim, so an accepted `" ops"` would be a config the
		// engine runs and an editor underlines.
		"a padded name": "\" ops\"",
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			t.Parallel()
			err := rejects(t, "name: Acme\nunits:\n  - name: Core\n    channel: "+
				channel+"\n    roles:\n      - name: CTO\n", "units[0].channel")
			if !errors.Is(err, ErrShape) {
				t.Fatalf("want ErrShape, got %v", err)
			}
		})
	}

	// AND IT IS CHECKED AT EVERY DEPTH. Most of a real company's units are
	// children, and a rule that held for a root unit and not for the
	// identical unit one level down is not a rule.
	err := rejects(t, "name: Acme\nunits:\n  - name: Core\n    channel: core\n"+
		"    children:\n      - name: Platform\n        channel: \"#platform\"\n"+
		"        roles:\n          - name: SWE\n",
		"units[0].children[0].channel")
	if !errors.Is(err, ErrShape) {
		t.Fatalf("want ErrShape for a nested unit, got %v", err)
	}
}

// TWO UNITS IN ONE ROOM ON A VENDOR SURFACE IS A WARNING BESIDE EACH OF THEM,
// because fixing it means renaming one of the two and an author who sees it
// on only one cannot tell which.
//
// A warning rather than a refusal THERE: two teams that genuinely stand up
// together in one Slack channel is a real company, and so is a unit split
// in the chart before its own room exists. On Chatlet the engine builds
// the room and a room belongs to one unit, so the same shape is an admission
// rule instead (unitrooms_test.go).
func TestAChannelTwoUnitsDeclareIsWarnedAboutBesideBoth(t *testing.T) {
	t.Parallel()
	c := mustCompany(t, "name: Acme\n"+slackBlock+"units:\n"+
		"  - name: Product\n    id: product\n    channel: delivery\n"+
		"    roles:\n      - name: PM\n"+
		"  - name: Engineering\n    id: engineering\n    channel: delivery\n"+
		"    roles:\n      - name: CTO\n")
	if got := c.ChatBackendFor(); got != ChatVendor {
		t.Fatalf("the fixture's chat is %q — the advisory is the vendor surface's", got)
	}

	var located []string
	for _, w := range channelWarnings(c) {
		if w.Kind != WarningAdvisory {
			t.Errorf("warning at %s is a %s, want an advisory", w.Path, w.Kind)
		}
		located = append(located, w.Path+" "+w.Unit)
		if !strings.Contains(w.Message, "delivery") {
			t.Errorf("warning at %s does not name the channel: %q", w.Path, w.Message)
		}
	}
	want := []string{"units[0].channel Product", "units[1].channel Engineering"}
	if strings.Join(located, ", ") != strings.Join(want, ", ") {
		t.Fatalf("warnings = %v, want one beside each unit: %v", located, want)
	}
	// AND EACH NAMES THE OTHER, which is the half a path cannot carry: a
	// warning that says "this channel is shared" without saying with what
	// sends its reader looking through the whole chart.
	for _, w := range channelWarnings(c) {
		if w.Unit == "Product" && !strings.Contains(w.Message, "Engineering") {
			t.Errorf("the warning on Product does not name Engineering: %q", w.Message)
		}
	}

	// AND A CHILD THAT INHERITS ITS PARENT'S IS NOT A COLLISION. Inheritance
	// is the feature: reading the effective channel rather than the declared
	// one would warn about every team in a division that named a room once.
	inherits := mustCompany(t, "name: Acme\n"+slackBlock+"units:\n"+
		"  - name: Engineering\n    id: engineering\n    channel: delivery\n"+
		"    roles:\n      - name: CTO\n"+
		"    children:\n      - name: Platform\n        id: platform\n"+
		"        roles:\n          - name: SWE\n")
	if got := channelWarnings(inherits); len(got) != 0 {
		t.Errorf("an inherited channel warned: %v", got)
	}
}

// A CHATLET COMPANY WITH NO UNIT ROOMS is the other half: the engine opens
// a channel for each one a unit declares and keeps its members to the chart,
// so a company that declares none has no room any team owns until somebody
// opens one by hand and fills it by hand.
func TestAChatletCompanyWithNoChannelsIsWarnedAbout(t *testing.T) {
	t.Parallel()
	const chart = "name: Acme\nunits:\n  - name: Product\n    id: product\n" +
		"    roles:\n      - name: PM\n" +
		"  - name: Engineering\n    id: engineering\n    roles:\n      - name: CTO\n"

	c := mustCompany(t, chart)
	warnings := channelWarnings(c)
	if len(warnings) != 1 {
		t.Fatalf("warnings = %+v, want one about the missing channels", warnings)
	}
	// ONCE FOR THE COMPANY, at the first unit's `channel`: that is the line
	// an author adds one to, and the sentence carries the half the path
	// cannot — that it is about every unit here.
	if w := warnings[0]; w.Kind != WarningAdvisory || w.Path != "units[0].channel" ||
		w.Unit != "Product" || !strings.Contains(w.Message, "no unit in this company") {
		t.Fatalf("warning = %+v, want one advisory at units[0].channel", w)
	}
	// WHAT IT SAYS IS TRUE, in both directions. A unit's room is the one
	// kind whose members the org chart keeps, and that is the whole of what
	// a company without one is missing — a person can still open a room
	// from the dashboard. The message once said nothing else opens one and
	// no team had anywhere to talk, which an author who has opened a room
	// knows is false, and an advisory that overstates is one an author
	// learns to skip.
	message := warnings[0].Message
	for _, says := range []string{"members follow the org chart", "opens one by hand"} {
		if !strings.Contains(message, says) {
			t.Errorf("warning = %q, want it to say %q", message, says)
		}
	}
	for _, overstates := range []string{"nothing else opens", "anywhere to talk"} {
		if strings.Contains(message, overstates) {
			t.Errorf("warning = %q claims %q, and a person can open a room "+
				"from the dashboard", message, overstates)
		}
	}

	// ONE DECLARED CHANNEL SILENCES IT: the company has a room, and which
	// units get their own after that is its own business.
	if got := channelWarnings(mustCompany(t, strings.Replace(chart, "  - name: Product\n",
		"  - name: Product\n    channel: product\n", 1))); len(got) != 0 {
		t.Errorf("a company with one channel warned: %v", got)
	}

	// AND A VENDOR COMPANY IS NOT WARNED, because the rooms are already
	// there: somebody made them in Slack, and a unit that names none
	// costs a line in a prompt rather than a place to talk.
	if got := channelWarnings(mustCompany(t, chart+slackBlock)); len(got) != 0 {
		t.Errorf("a vendor-chat company warned about channels: %v", got)
	}

	// AND SO IS A COMPANY WITH NO UNITS. There is no line to write the
	// channel on, and a warning pointing at nothing is one nobody can act
	// on.
	if got := channelWarnings(mustCompany(t, "name: Acme\nroles:\n  - name: CEO\n")); len(got) != 0 {
		t.Errorf("a company with no units warned about channels: %v", got)
	}
}

// WHATEVER A COMPANY'S CHAT IS NAMED FITS A DECISION'S RECORD, which is refused
// rather than cut: an agent whose chat has a longer name could promise nothing there.
func TestTheNameOfAnyChatFitsADecisionsRecord(t *testing.T) {
	t.Parallel()
	if module.MaxName > decision.MaxInformSurface {
		t.Errorf("a connection's name may have %d characters, and a decision's record holds %d",
			module.MaxName, decision.MaxInformSurface)
	}
}

// channelWarnings is every warning this company carries at a unit's
// `channel` — the only place either channel advisory is written.
//
// FILTERED BY PLACE RATHER THAN COUNTED WHOLE, because these fixtures are
// companies of agents alone and other advisories are about exactly that (a
// company nobody can join is told so at `roles`); a case that counted every
// warning would be asserting the set rather than the rule it names. Anything
// at a `channel` is kept whatever it says, so a third warning written there
// still fails the counts above.
func channelWarnings(c *Company) []Warning {
	var out []Warning
	for _, w := range c.Warnings() {
		if strings.HasSuffix(w.Path, ".channel") {
			out = append(out, w)
		}
	}
	return out
}
