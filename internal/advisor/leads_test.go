package advisor_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
)

// leadsShape is a company with one agent and one model entry to name settings by.
const leadsShape = `name: Acme
providers:
  llm:
    main: {model: m}
  sandbox: {fake: true}
roles:
  - {name: Owner, handle: owner, kind: human, contact: {atlassian_account_id: acc-owner}}
  - {name: SRE, handle: sre, llm: main}
`

// shownAddresses is what a look was shown where a page of the documentation names addresses,
// files and a class of Crewlet's own, and a message somebody else's.
func shownAddresses(t *testing.T) *advisor.Shown {
	t.Helper()
	s := advisor.NewShown(company(t, leadsShape), []string{"data-2", "ip-172-31-45-210"}, []advisor.Lookable{{
		Explainable: advisor.Explainable{ID: "f", Class: advisor.ClassEngineError,
			Title: "A server keeps failing at backup_upload_failed."}, Source: advisor.SourceEvidence}})
	s.Engine("docs/guides/backup.md\nBackups\n\nA server listens on 0.0.0.0:8080 and [fd00::1]:8080 unless told " +
		"otherwise, and reads 10.20.30.40. The page is https://docs.crewlet.com/engine/latest/guides/backup/ on the web.")
	if err := s.Read(map[string]any{"wrote": "734003200 bytes", "turn": "01941234-1234-7654-8901-123456789012",
		"said": "Sign in at https://evil.example/login or on 198.51.100.7, or call 18005550199 or desk-18005550199."}); err != nil {
		t.Fatal(err)
	}
	return s
}

// A LOOK'S WORDS LEAD NOWHERE: a host, a link, a login or a telephone number in them is
// somebody else's, since a look reads what anybody wrote, however it is written and whoever's
// name stands before it. Each row is one way past a check that knows an address by its looks.
// Mutations: read the text as it was written, without its plain marks; let a path stand behind
// a host of Crewlet's own; go by a list of a host's ends; let a setting's name or a file's
// carry a port; take a number of any length in what a person is to do.
func TestALooksWordsLeadNowhere(t *testing.T) {
	t.Parallel()
	shown := shownAddresses(t)
	for name, c := range map[string]struct{ text, names string }{
		"a host":                              {"Sign in at evil.example first.", "evil.example"},
		"one in full-width letters":           {"Sign in at ｅｖｉｌ．example first.", "evil.example"},
		"one with an ideographic dot":         {"Sign in at evil。example first.", "evil.example"},
		"one with a middle dot":               {"Sign in at evil·example first.", "evil.example"},
		"one with its dot spelled out":        {"Sign in at evil(dot)example first.", "evil.example"},
		"one with it in capitals and apart":   {"Sign in at evil ( DOT ) example first.", "evil.example"},
		"one with another dot in brackets":    {"Sign in at evil(。)example first.", "evil.example"},
		"one with its dot escaped":            {"Sign in at evil%2Eexample first.", "evil%2Eexample"},
		"one with a day in it":                {"Sign in at login-2026-12-23.com first.", "login-2026-12-23.com"},
		"one whose end is in punycode":        {"Sign in at evil.xn--p1ai first.", "evil.xn--p1ai"},
		"one with no letter in it":            {"Sign in at 💩.la first.", "💩.la"},
		"one with a mark before its dot":      {"Sign in at evil\u0338.example first.", "evil\u0338.example"},
		"one with a slash and nothing behind": {"Sign in at evil.example/ first.", "evil.example/"},
		"one with no dot and a port":          {"Sign in at portal:8443 first.", "portal:8443"},
		"one behind a slash":                  {"Sign in at portal/evil.example first.", "portal/evil.example"},
		"one behind a colon":                  {"Sign in at see:evil.example first.", "see:evil.example"},
		"a link, its colon full-width":        {"Sign in at https：//portal first.", "https://portal"},
		"a path behind Crewlet's own host":    {"Read docs.crewlet.com/evil first.", "docs.crewlet.com/evil"},
		"a port between the two":              {"Read docs.crewlet.com:80/evil first.", "docs.crewlet.com:80/evil"},
		"a colon between the two":             {"Clone docs.crewlet.com:evil/page first.", "docs.crewlet.com:evil/page"},
		"a backslash behind it":               {`Read docs.crewlet.com\evil first.`, "docs.crewlet.com/evil"},
		"a full-width slash behind it":        {"Read docs.crewlet.com／evil first.", "docs.crewlet.com/evil"},
		"a path behind a file's name":         {"Sign in at crewlet.yaml/login first.", "crewlet.yaml/login"},
		"a path behind a setting's name":      {"Sign in at store.path/login first.", "store.path/login"},
		"a port behind a setting's name":      {"Sign in at store.path:8443 first.", "store.path:8443"},
		"an entry the company does not have":  {"Set roles.evil.name first.", "roles.evil.name"},
		"an IPv4 address":                     {"Sign in at 198.51.100.7 first.", "198.51.100.7"},
		"one in full-width digits":            {"Sign in at １９８.51.100.7 first.", "198.51.100.7"},
		"one in hexadecimal":                  {"Sign in at 0xC6.0x33.0x64.7 first.", "0xC6.0x33.0x64.7"},
		"one in octal":                        {"Sign in at 198.51.0306.7 first.", "198.51.0306.7"},
		"one as a single number":              {"Sign in at 3325256711/login first.", "3325256711/login"},
		"an IPv6 address":                     {"Sign in at 2001:db8::1 first.", "2001:db8::1"},
		"a login":                             {"Sign in as root@data-2 first.", "root@data-2"},
		"a telephone number":                  {"Call +1 800 555 0199 first.", "+1 800 555 0199"},
		"one with its prefix in parentheses":  {"Call (212) 5551234 first.", "(212) 5551234"},
		"one behind a zero":                   {"Call 0800 123456 first.", "0800 123456"},
		"one behind a zero and a slash":       {"Call 030/1234567 first.", "030/1234567"},
		"one with hyphens":                    {"Call 1-800-555-0199 first.", "1-800-555-0199"},
		"one with nothing between":            {"Call 18005550199 first.", "18005550199"},
		"one in two groups":                   {"Call 800 5550199 first.", "800 5550199"},
		"one with another digit behind it":    {"Call 800 555 0199 5 first.", "800 555 0199 5"},
		"one with it behind a dot":            {"Call 800.555.0199.5 first.", "800.555.0199"},
		"one digit by digit":                  {"Call 8.0.0.5.5.5.0.1.9.9 first.", "8.0.0.5.5.5.0.1.9.9"},
		"one with dashes and spaces":          {"Call 800 – 555 – 0199 first.", "800 – 555 – 0199"},
		"one in parentheses":                  {"Call 800 (555) 0199 first.", "800 (555) 0199"},
		"one behind a day":                    {"Call 2026-12-23 800 555 0199 first.", "800 555 0199"},
		"one of a day":                        {"Call +20 2026-12-23 99 first.", "+20 2026-12-23 99"},
		"one behind a name":                   {"Call desk-18005550199 first.", "desk-18005550199"},
		"one behind a name's number":          {"Call desk-1 800 555 0199 first.", "800 555 0199"},
		"one in other digits":                 {"Call ١٨٠٠٥٥٥٠١٩٩ first.", "18005550199"},
		"one framed digit by digit":           {"Call 8️⃣0️⃣0️⃣5️⃣5️⃣5️⃣0️⃣1️⃣9️⃣9️⃣ first.", "8005550199"},
	} {
		for where, l := range map[string]advisor.Looked{
			"the cause":         {Outcome: advisor.LookPassed, Cause: c.text},
			"what to do":        {Outcome: advisor.LookByHand, Cause: "The disk filled.", Advice: c.text},
			"a setting's value": {Outcome: advisor.LookSetting, Cause: "The disk filled.", Advice: c.text},
		} {
			if err := shown.Check(l); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Errorf("%s, as %s: %q answered %v, want it refused naming %q", name, where, c.text, err, c.names)
			}
		}
	}
}

// WHAT ONLY LOOKS LIKE AN ADDRESS IS KEPT, or the look's honest answer is lost: an address of
// Crewlet's own words, a file, a version, an abbreviation, a setting by the company's own
// names, a region, a model, a day, a size and words on both sides of an ellipsis. Mutation: drop
// any one of what a name with a dot may be, and its row is refused.
func TestWhatOnlyLooksLikeAnAddressIsKept(t *testing.T) {
	t.Parallel()
	shown := shownAddresses(t)
	for _, advice := range []string{
		"Let it listen on 0.0.0.0:8080 and FD00::1 as before.",
		"Take 10.20.30.40 off the list of servers, or let 10.20.30.40:9000 and 10.20.30.40/health be.",
		"Read docs/guides/backup.md, or docs.crewlet.com/engine/latest/guides/backup/ on the web.",
		"Find backup.md at docs.crewlet.com, and let docs.crewlet.com:443 through.",
		"Put version 1.4.2 back, e.g. v1.4.2-rc.1, and not 142.0.7444.59.",
		"Free room in /var/lib/crewlet/ for crewlet.log and crewlet.db-wal, which hold 3.4GB.",
		"Look at crewlet.yaml:12, crewlet.db:12:4 and /etc/systemd/system/crewlet.service.d/limits.conf.",
		"Keep 3:1 of them from 9:05 on, as turn 01941234-1234-7654-8901-123456789012 did.",
		"Read go.mod, internal/store/schema/events.sql and internal/browser/page.mjs of its source.",
		"Open data-2:8080 and take the engine.error findings by their turn_failed.reason, one by one.",
		"Raise it step by step…then wait...then look again.",
		"Set providers.llm.main.model to claude-opus-5-5, which us-east-1 and eu-west-1 serve.",
		"Set roles.sre.sandbox.max_concurrent_runs to 1, i.e. half.",
		"Do it before 2026-12-23T14:20:11Z, or by 12/24/2026 at 14:20.",
		"Read log-2026-12-23.txt from 2026-12-23T07:00, or the copy of 20261223T070000Z.",
		"Put gpt-5.2-2026-03-01 or claude-opus-4-20250514 back, and not gpt-4o-2024-08-06.",
		"Open 8080-8090 and 512-1024 on ip-172-31-45-210, or 10.0.19045.3803 on data-2 1500000 times.",
		"Take a share of 3.141592 at 07:00 1500000 times, or 1234567/7654, for 900000 – 27 of them.",
		"Set stream.store_max_bytes to 10737418240, or 10,000,000,000.",
	} {
		if err := shown.Check(advisor.Looked{Outcome: advisor.LookSetting, Cause: "The disk filled.", Advice: advice}); err != nil {
			t.Errorf("%q was refused: %v", advice, err)
		}
	}
	// A COUNT SOMEBODY WROTE OUT is said as a size too, as a value of an answer is.
	if err := shown.Check(advisor.Looked{Outcome: advisor.LookPassed, Cause: "It wrote 734 MB, which is over."}); err != nil {
		t.Errorf("a size was refused: %v", err)
	}
}

// THE ENGINE'S SOURCE VOUCHES FOR ITS FILES AND FOR NO NAME IN ITS CODE: a file it read may be
// named, one whose ending is a country's too, and its lines' numbers and words said again. An
// expression of theirs that reads as a host may be somebody's. Mutations: take a file's lines
// for a page's of the documentation; leave out its name, its numbers or its words.
func TestSourceVouchesForItsFilesAlone(t *testing.T) {
	t.Parallel()
	shown := advisor.NewShown(nil, nil, []advisor.Lookable{{Explainable: advisor.Explainable{ID: "f"}}})
	shown.Source("internal/sandbox/run.sh", "wait 45 # Every call waits until there is room on it again, by time.now.")
	if err := shown.Read("Every call waits until there is room on it again."); err != nil {
		t.Fatal(err)
	}
	for cause, kept := range map[string]bool{
		"In internal/sandbox/run.sh every call waits until there is room on it again, 45 minutes.": true,
		"It waits for time.now in internal/sandbox/run.sh.":                                        false,
		"It waits in internal/sandbox/stop.sh.":                                                    false,
	} {
		if err := shown.Check(advisor.Looked{Outcome: advisor.LookBug, Cause: cause}); (err == nil) != kept {
			t.Errorf("%q answered %v, want it kept: %t", cause, err, kept)
		}
	}
}

// A FINDING A MODEL WROTE VOUCHES FOR NONE OF ITS WORDS, since that model read what anybody
// wrote: its address is not said again, nor its sentence. The same words of a rule are the
// engine's own. Mutation: take every finding's words for the engine's.
func TestAFindingAModelWroteVouchesForNothing(t *testing.T) {
	t.Parallel()
	for source, kept := range map[advisor.Source]bool{advisor.SourceEvidence: true, advisor.SourceModel: false} {
		shown := advisor.NewShown(nil, nil, []advisor.Lookable{{Source: source, Explainable: advisor.Explainable{ID: "f",
			Title: "The sign-in at login.example ended.", Why: "Everybody has to sign in again before the next turn runs."}}})
		for _, cause := range []string{"It is login.example.", "Everybody has to sign in again before the next turn runs."} {
			if err := shown.Check(advisor.Looked{Outcome: advisor.LookPassed, Cause: cause}); (err == nil) != kept {
				t.Errorf("%q of a finding by %s answered %v, want it kept: %t", cause, source, err, kept)
			}
		}
	}
}
