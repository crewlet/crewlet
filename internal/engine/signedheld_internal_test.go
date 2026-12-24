package engine

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/assistant/live"
	"github.com/crewlet/crewlet/internal/codesearch"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/queue"
	queuemem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// EACH SIGNED CHANNEL'S GUARDS COUNT INTO THAT CHANNEL'S GAUGE: every guard a
// channel binds moves one reading, so two guards on one channel read their
// sum and another channel's guards read apart.
//
// Mutation: idsHeld drops the channel attribute: both channels share one
// series, red.
func TestEachSignedChannelsGuardsCountIntoItsOwnGauge(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	meter := idsHeld(rec)
	first, second := meter("estate"), meter("estate")
	first(3)
	second(4)
	second(-2)
	meter("code.search")(1)
	got := map[string]float64{}
	for _, s := range rec.Read() {
		if s.Name == metrics.SignedaskIDsHeld {
			got[s.Attrs["channel"]] = s.Value
		}
	}
	if got["estate"] != 5 || got["code.search"] != 1 || len(got) != 2 {
		t.Errorf("ids_held reads %v, want estate 5 and code.search 1", got)
	}
}

// THE IDS_HELD GAUGE NAMES EVERY CHANNEL A NODE ANSWERS REQUESTS ON, and no
// other: its catalogue text is what an operator reads to know which channels
// a reading can carry. The channels are the two-way ones the domain gate
// builds (claimedDomains, which TestEverySignedChannelTheTreeBuildsIsClaimed
// holds the tree to), each named by its request domain.
//
// Mutation: drop `browser.view` from the gauge's text, red.
func TestTheIDsHeldGaugeNamesEveryChannelThatTakesRequests(t *testing.T) {
	t.Parallel()
	var built []string
	for domain := range claimedDomains(t) {
		if name, ok := strings.CutSuffix(domain, ".request"); ok {
			built = append(built, name)
		}
	}
	var shows string
	for _, inst := range metrics.Catalogue() {
		if inst.Name == metrics.SignedaskIDsHeld {
			shows = inst.Shows
		}
	}
	_, rest, found := strings.Cut(shows, "by `channel` (")
	list, _, closed := strings.Cut(rest, ")")
	if !found || !closed {
		t.Fatalf("the gauge's text names no channel list: %q", shows)
	}
	var named []string
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(list, -1) {
		named = append(named, m[1])
	}
	slices.Sort(built)
	slices.Sort(named)
	if !slices.Equal(built, named) {
		t.Errorf("the gauge's text names %v, and the node answers requests on %v", named, built)
	}
}

// A WITHDRAWN CODE-SEARCH ANSWERER'S IDS LEAVE THE GAUGE: a failed start is
// torn down and retried, each start serving an answerer of its own, so the
// gauge counts only the ids of the one serving now, never every start's. On a
// node with no broker the answerer is this node's own; on a fleet's it serves
// the broker's subject, and the withdrawal closes it after it stops answering.
//
// Mutation: either withdrawal does not close the answerer: code.search reads
// 2 on that branch, red.
func TestAWithdrawnCodeSearchAnswerersIDsLeaveTheGauge(t *testing.T) {
	t.Parallel()
	for name, backends := range map[string]func(*testing.T) *Backends{
		"on a node with no broker": func(*testing.T) *Backends { return nil },
		"on a fleet's broker": func(t *testing.T) *Backends {
			q := queuemem.NewBroker().Client()
			if err := q.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = q.Stop(context.Background()) })
			return &Backends{Queue: q}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withdrawnAnswerersLeaveTheGauge(t, backends(t))
		})
	}
}

func withdrawnAnswerersLeaveTheGauge(t *testing.T, backends *Backends) {
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := newCodeSearchWire(recordseal.OneKey("k1", "the code search gauge's fleet key material"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{codeSearchWire: wire, metrics: rec, answerBudget: queue.NewAnswerBudget(nil),
		backends: backends}
	ask := func() {
		t.Helper()
		sealed, err := wire.SealRequest(codesearch.Request{Version: codesearch.Protocol, ID: signedask.NewID(),
			Deadline: time.Now().Add(time.Minute), BudgetMS: signedask.WaitMS(time.Minute),
			Assign: map[string][]codesearch.Assigned{"git-a": {{RepoID: "id-a", Name: "a"}}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.askCodeSearch(t.Context(), sealed, func([]byte) bool { return true }); err != nil {
			t.Fatal(err)
		}
	}
	failed, err := e.serveCodeSearch(t.Context(), "git-a", noCodeReads{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	ask()
	if n := idsHeldOf(rec, codesearch.Channel); n != 1 {
		t.Fatalf("after one search the first answerer holds %v ids, want 1", n)
	}
	if err := failed(t.Context()); err != nil {
		t.Fatal(err)
	}
	retried, err := e.serveCodeSearch(t.Context(), "git-a", noCodeReads{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = retried(context.Background()) })
	ask()
	if n := idsHeldOf(rec, codesearch.Channel); n != 1 {
		t.Errorf("after the retried answerer's one search the gauge reads %v ids, want 1", n)
	}
}

// EVERY GUARD A NODE BUILDS AS IT BOOTS COUNTS INTO ITS OWN GAUGE: a node on
// a broker builds, in New, the guard of each channel it answers on, each
// bound to the ids_held gauge of its own recorder, so every channel's series
// is there before any request. It holds a tool bridge and no ingress, so it
// serves its seats' browsers and joins the bridge's relay. The channels are
// the domain gate's two-way ones but those built elsewhere: the assistant's
// (cmd/crewlet's TestAServedNodesAssistantCountsItsGuardsIntoItsGauge), code
// search's (the test above), a code repair's (its own suite's) and an
// exchange's frames (httprelay).
//
// Mutation: drop any owner's Held: New panics, red; bind one to another
// meter: its series is missing, red.
func TestEveryGuardANodeBuildsAsItBootsCountsIntoItsGauge(t *testing.T) {
	t.Parallel()
	elsewhere := map[string]bool{live.ReplayChannel: true, live.StopChannel: true,
		codesearch.Channel: true, codeRepairChannel: true, mcpbridge.RelayName + ".frame": true}
	var want []string
	for domain := range claimedDomains(t) {
		if name, ok := strings.CutSuffix(domain, ".request"); ok && !elsewhere[name] {
			want = append(want, name)
		}
	}
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := mcpbridge.New(mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"),
		BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	aRunningNodeBooted(t, nativeCleanupCompany, Options{Metrics: rec, Bridge: bridge},
		func(b *config.Bootstrap) { b.Node.Roles = []string{"data", "seats", "workers"} }, nil)
	var got []string
	for _, s := range rec.Read() {
		if s.Name == metrics.SignedaskIDsHeld {
			got = append(got, s.Attrs["channel"])
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("a booted node counts the ids of %v, want %v", got, want)
	}
}

// noCodeReads is a node's git reads that a search assigning it nothing never
// reaches.
type noCodeReads struct{}

func (noCodeReads) Read(context.Context, gitlet.GitQuery) (gitlet.GitAnswer, error) {
	return gitlet.GitAnswer{}, errors.New("no repository is assigned here")
}

// idsHeldOf is channel's ids_held reading in rec.
func idsHeldOf(rec *metrics.Recorder, channel string) float64 {
	for _, s := range rec.Read() {
		if s.Name == metrics.SignedaskIDsHeld && s.Attrs["channel"] == channel {
			return s.Value
		}
	}
	return 0
}
