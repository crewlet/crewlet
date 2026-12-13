package prefetch

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A NOTE TOLD THROUGH A POSITION BEFORE A TOLD CHANGE THAT NAMES IT IS MARKED,
// by the newest such change on the access log, as a whole word in any case; a
// note told through the change or past it, naming none of its terms, or not on
// one known stream with it, is shown as it was.
//
// Mutation: mark a note told through the change itself, order across streams,
// or pick the newest change by its instant, and a row goes red.
func TestANoteToldBeforeAChangeNamingItIsMarked(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 10, d, 9, 0, 0, 0, time.UTC) }
	keyed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(p int64) types.ToldPosition {
		return types.ToldPosition{Stream: "access", Packed: p, KeyedTo: keyed}
	}
	remade := at(1)
	remade.KeyedTo = keyed.Add(time.Hour)
	told := []ToldChange{
		{Position: at(10), At: day(10), Vendor: "Cloudflare", Terms: []string{"Cloudflare", "Operate", "Secure"}},
		{Position: at(20), At: day(20), Vendor: "SSH", Terms: []string{"SSH", "api-1"}},
		// THE NEWEST BY POSITION, its instant earlier: two nodes' clocks
		// order nothing.
		{Position: at(25), At: day(5), Vendor: "Cloudflare", Terms: []string{"Cloudflare", "Secure", "Configure"}},
	}
	cases := []struct {
		name, content string
		through       types.ToldPosition
		want          string
	}{
		{"newest matching change", "Agents cannot purge the CLOUDFLARE cache.", at(1),
			" (written before your Cloudflare access changed on 2026-10-05; check Your access)"},
		{"a host id is a whole word", "Deploys to api-1 need a person.", at(1),
			" (written before your SSH access changed on 2026-10-20; check Your access)"},
		{"only changes after the note", "We have no SSH to api-1.", at(21), ""},
		{"told through the change itself", "We have no SSH to api-1.", at(20), ""},
		{"a longer word is not the term", "Run cloudflared locally and api-12 is fine.", at(1), ""},
		{"no term at all", "Agents cannot touch production.", at(1), ""},
		{"an unknown position", "Cloudflare is read only.", types.ToldPosition{}, ""},
		{"a remade stream", "Cloudflare is read only.", remade, ""},
	}
	for _, c := range cases {
		entry := learning.DiaryEntry{ID: "n", Content: c.content, ToldThrough: c.through}
		if got := WrittenBefore(entry, told); got != c.want {
			t.Errorf("%s: suffix = %q, want %q", c.name, got, c.want)
		}
	}
	clock := fleettime.New(func() time.Time { return day(1) }, nil)
	entry := learning.DiaryEntry{ID: "n", Content: "Cloudflare is read only.", ToldThrough: at(1),
		CreatedAt: clock.Started(), Kind: learning.DiaryShort, TTLUntil: clock.LapseIn(29 * 24 * time.Hour)}
	got := renderMemory(provenance.NewBoundary(), entry, told)
	want := "- Cloudflare is read only. (written before your Cloudflare access changed on " +
		"2026-10-05; check Your access) _(short-lived; expires 2026-10-30)_"
	if got != want {
		t.Errorf("rendered = %q, want %q", got, want)
	}
	if got := renderMemory(provenance.NewBoundary(), entry, nil); strings.Contains(got, "written before") {
		t.Errorf("a note was marked with no told change: %q", got)
	}
}
