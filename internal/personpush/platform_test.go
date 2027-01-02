package personpush

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notice"
)

// platformCases are the platform's notices as the engine raises them, each with
// what an administrator is told and where a press goes.
var platformCases = map[string]struct {
	notice                notice.Notice
	id, title, text, open string
}{
	"an alarm": {notice.Notice{Class: string(advisor.ClassEngineAlarm), Title: "The disk is nearly full",
		Alarm: "store_disk_low", Person: "Free some room.",
		Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: "store_disk_low"}},
		"engine.alarm/store_disk_low", "The disk is nearly full", "Free some room.",
		"#/inbox/condition/alarm-store_disk_low"},
	"an alarm the Advisor has found": {notice.Notice{Class: string(advisor.ClassEngineAlarm),
		Title: "The disk is nearly full", Alarm: "store_disk_low", Person: "Free some room.",
		Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: "store_disk_low"},
		Finding: &notice.FindingRef{ID: "f-1", Title: "Disk", Fix: "Fix it."}},
		"engine.alarm/store_disk_low", "The disk is nearly full", "Free some room.",
		"#/inbox/condition/alarm-store_disk_low"},
	"a tool server's alarm": {notice.Notice{Class: string(advisor.ClassEngineAlarm), Title: "A tool server is down: linear",
		Alarm: "mcp_server_failing", Person: "Open it.",
		Subject: advisor.Subject{Kind: advisor.SubjectToolServer, Name: "linear"}},
		"engine.alarm/mcp_server_failing/linear", "A tool server is down: linear", "Open it.",
		"#/inbox/condition/alarm-mcp_server_failing-linear"},
	"a model's alarm": {notice.Notice{Class: string(advisor.ClassEngineAlarm), Title: "A model cannot sign in: claude",
		Alarm: "llm_sign_in_refused", Person: "Sign it in.",
		Subject: advisor.Subject{Kind: advisor.SubjectModel, Name: "claude"},
		Finding: &notice.FindingRef{ID: "f-1", Title: "Sign in", Fix: "Fix it."}},
		"engine.alarm/llm_sign_in_refused/claude", "A model cannot sign in: claude", "Sign it in.",
		"#/inbox/condition/alarm-llm_sign_in_refused-claude"},
	"a finding": {notice.Notice{Class: string(advisor.ClassEngineError), Title: "raised", Person: "raised",
		Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev", Name: "Developer"},
		Finding: &notice.FindingRef{ID: "f-1", Title: "Developer cannot sign in", Fix: "Sign it in again."}},
		"engine.error//dev/", "Developer cannot sign in", "Sign it in again.", "#/inbox/condition/setup-f-1"},
	"an alarm's finding not raised yet": {notice.Notice{Class: string(advisor.ClassNoVerifiedBackup),
		Alarm: "backup_overdue", Title: "No backup is verified", Person: "Take one.",
		Subject: advisor.Subject{Kind: advisor.SubjectCompany}},
		"durability.no_verified_backup/", "No backup is verified", "Take one.", "#/inbox/condition/alarm-backup_overdue"},
	"a moved redirect": {notice.Notice{Class: notice.ClassOAuthRedirectMoved, Title: "Add the new address",
		Person: "Each client lists it.", Subject: advisor.Subject{Kind: advisor.SubjectCompany}},
		"oauth_redirect_moved/", "Add the new address", "Each client lists it.",
		"#/inbox/condition/notice-oauth_redirect_moved"},
	"a retiring API version": {notice.Notice{Class: notice.ClassAPIVersionRetiring, Title: "Jira retires version 3",
		Person: "Move on.", Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "jira/3"}},
		"api_version_retiring/jira/3", "Jira retires version 3", "Move on.",
		"#/inbox/condition/notice-api_version_retiring-jira/3"},
	"a clock an app refuses": {notice.Notice{Class: notice.ClassClockSkew, Title: "Acme refuses what Crewlet signs",
		Person: "Set the clock.", Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "acme"}},
		"clock_skew/acme", "Acme refuses what Crewlet signs", "Set the clock.",
		"#/inbox/condition/notice-clock_skew-acme"},
	"a server that asks to join": {notice.Notice{Class: notice.ClassNodeJoinWaiting, Title: "A server asks to join: build-box",
		Person: "Let it in.", Subject: advisor.Subject{Kind: advisor.SubjectNode, Name: "7k3m9qxv"}},
		"node_join_waiting/7k3m9qxv", "A server asks to join: build-box", "Let it in.",
		"#/inbox/condition/notice-node_join_waiting-7k3m9qxv"},
}

// AN ADMINISTRATOR IS TOLD A PLATFORM NOTICE IN THE WORDS IT HAS, a finding's
// where its fix ends it, and a press opens the Inbox's own row of it. It is told
// undated: the condition stood before it was theirs to hear of.
//
// Mutation: open a finding's row by its class, and nothing is there; date one by
// its condition, and an administrator who looked in between is not told.
func TestHowAPlatformNoticeIsSaid(t *testing.T) {
	t.Parallel()
	for name, tc := range platformCases {
		tc.notice.Since = noon
		want := Item{Source: SourcePlatform, ID: tc.id, Group: GroupNeedsYou, Title: tc.title, Text: tc.text,
			Open: tc.open}
		if got, told := Platform(tc.notice); !told || got != want {
			t.Errorf("%s: said (told: %v)\n%+v, want\n%+v", name, told, got, want)
		}
	}
	for name, n := range map[string]notice.Notice{
		"a conversation the engine holds": {Class: notice.ClassConversationHeld, Title: "Held", Person: "Write on it.",
			Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev"}},
		"an email budget that is used up": {Class: notice.ClassEmailBudgetSpent, Title: "No more emails come in today",
			Person: "The limit is reached.", Subject: advisor.Subject{Kind: advisor.SubjectCompany, Name: "received-day-2026-12-28"}},
		"an alarm this build has no words for": {Class: string(advisor.ClassEngineAlarm), Alarm: "newer_alarm",
			Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: "newer_alarm"}},
	} {
		if got, told := Platform(n); told {
			t.Errorf("%s: told %+v", name, got)
		}
	}
}

// A SEAT RENAMED IS THE SAME SEAT: a notice about it told once stays told.
func TestAPlatformNoticeIsKnownByWhatDoesNotChange(t *testing.T) {
	t.Parallel()
	about := func(s advisor.Subject) string {
		item, _ := Platform(notice.Notice{Class: "c", Title: "t", Subject: s})
		return item.ID
	}
	before := advisor.Subject{Kind: advisor.SubjectSchedule, Seat: "dev", Schedule: "standup", Name: "Standup"}
	renamed, other := before, before
	renamed.Name, other.Schedule = "Morning standup", "retro"
	if about(before) != about(renamed) {
		t.Errorf("a renamed schedule's notice is %q, and was %q", about(renamed), about(before))
	}
	if about(before) == about(other) {
		t.Errorf("two schedules of one seat are both %q", about(other))
	}
}

// EVERY CONDITION A PRESS OPENS IS ONE THE INBOX DRAWS, by the id its row is
// given in dashboard/src/lib/attention.ts: a name of its own, or a name and what
// it is about.
//
// Mutation: spell one of the names another way here or there, and the press
// opens an Inbox that says the item is gone.
func TestEveryConditionAPressOpensIsOneTheInboxDraws(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(clientsource.Tree(t).Dir(), "lib", "attention.ts"))
	if err != nil {
		t.Fatal(err)
	}
	drawn := regexp.MustCompile("\\bid: (?:\"([^\"]+)\"|`([^`$]+)(\\$\\{)?)").FindAllStringSubmatch(string(raw), -1)
	if len(drawn) < 8 {
		t.Fatalf("found %d ids in the dashboard's conditions, so this certified nothing", len(drawn))
	}
	known := func(id string) bool {
		for _, d := range drawn {
			if id == d[1] || d[3] != "" && strings.HasPrefix(id, d[2]) && len(id) > len(d[2]) {
				return true
			}
		}
		return false
	}
	opens := map[string]string{"what the atlas contradicts": Drift(atlas.ReviewItem{ID: "0f0e"}).Open}
	limit := 1
	company, _ := Budget(Stopped{Windows: []types.BudgetWindow{{Period: "day", Window: "d", Limit: &limit,
		RefusedAt: "2026-12-23T11:00:00Z", State: types.BudgetRefusing}}})
	opens["the company's limit"] = company.Open
	for name, tc := range platformCases {
		item, _ := Platform(tc.notice)
		opens[name] = item.Open
	}
	checked := 0
	for name, open := range opens {
		id, isCondition := strings.CutPrefix(open, "#/inbox/condition/")
		if !isCondition {
			continue
		}
		checked++
		if !known(id) {
			t.Errorf("%s opens the condition %q, which no row of the Inbox is", name, id)
		}
	}
	if checked < 8 {
		t.Fatalf("%d of the addresses open a condition, so this certified nothing", checked)
	}
}

// AN ID GOES INTO AN ADDRESS SO IT READS BACK WHOLE: its slashes part the
// address as the Inbox joins them, and nothing else of it is read as address.
func TestAnIDIsReadBackOutOfItsAddress(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{
		"op-1":            "#/inbox/notice/op-1",
		"op-1/ch-1":       "#/inbox/notice/op-1/ch-1",
		"what? #1 & 50%":  "#/inbox/notice/what%3F%20%231%20&%2050%25",
		"CREWLET:7:42/é.": "#/inbox/notice/CREWLET:7:42/%C3%A9.",
	} {
		if got := addressOf(noticeAddress, id); got != want {
			t.Errorf("%q opens at %q, want %q", id, got, want)
		}
	}
}
