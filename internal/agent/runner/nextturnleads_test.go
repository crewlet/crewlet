package runner_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// nextTurnCase is one case of testdata/next-turn-leads.json: what a next
// turn's probe read of the box its last turn left (one waiting here, a sealed
// one, the node the base's end names, one taken or gone), and the leads its continuation carries.
type nextTurnCase struct {
	Name   string   `json:"name"`
	Box    bool     `json:"box"`
	Sealed bool     `json:"sealed"`
	KeptOn bool     `json:"kept_on"`
	Lost   bool     `json:"lost"`
	Leads  []string `json:"leads"`
}

// A NEXT TURN'S CONTINUATION CARRIES THE LEADS THE SANDBOX IS TESTED WITH:
// testdata/next-turn-leads.json lists, for each read of its last turn's box,
// the leads the runner writes, and internal/sandbox's kept-box cases launch
// with exactly those (its runnerWrote), so none of them hands the sandbox a
// lead no runner writes. A lead written or dropped here turns this red first.
//
// Mutation: write Taken and Gone only for a box kept here, and this goes red.
func TestANextTurnsContinuationCarriesTheLeadsTheSandboxIsTestedWith(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/next-turn-leads.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []nextTurnCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			basis := baseBasis
			base := *basis.Base
			if c.Box {
				base.Box = &runner.KeptBoxBasis{}
			}
			if c.Sealed {
				base.Sealed = &executorkeep.BoxArchiveRow{Turn: base.Turn}
			}
			if c.KeptOn {
				base.KeptOn = "node-a"
			}
			base.BoxLost = c.Lost
			basis.Base = &base
			launcher := &probingLauncher{basis: basis}
			first, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}},
				buildOpts{launcher: launcher, calls: turnctx.NewCallLog()})
			if work, _, err := first.Execute(t.Context(), 1, "", nil); err != nil || !work.Suspended {
				t.Fatalf("the launch: %+v, %v", work, err)
			}
			s := launcher.last(t).Session
			if s == nil || !s.Basis.ContinuesBase() {
				t.Fatalf("the launch continues %+v, want the conversation's session", s)
			}
			if got := leadsOf(*s); !slices.Equal(got, c.Leads) {
				t.Errorf("the continuation carries %q, want %q as testdata/next-turn-leads.json lists", got, c.Leads)
			}
		})
	}
}

// leadsOf is the names of s's leads written, sorted: its plain string fields
// that are not empty.
func leadsOf(s runner.SessionContinuation) []string {
	v := reflect.ValueOf(s)
	var leads []string
	for _, f := range reflect.VisibleFields(v.Type()) {
		if f.Type == reflect.TypeFor[string]() && v.FieldByIndex(f.Index).String() != "" {
			leads = append(leads, f.Name)
		}
	}
	slices.Sort(leads)
	return leads
}
