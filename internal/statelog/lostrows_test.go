package statelog_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT THE ROWS HOLD AND THE LOG LOST, which keeps a node from adopting over it: a
// tail past the end, another record at the checkpoint, another stream, and a
// divergence remembered after the log lost the record that showed it. A record the
// trim removed says nothing, or a node that was only down would never adopt.
func TestWhatTheRowsHoldThatTheLogLost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change  func(*testing.T, *applyHarness)
		rebuilt bool
		wants   *statelog.LostRows
		says    string
	}{
		"the log holds them all": {},
		"a restored log ends below them": {
			change: func(_ *testing.T, h *applyHarness) { h.fetch.endAt(1) },
			wants:  &statelog.LostRows{Stream: probeStream, From: 2, To: 3},
			says:   "records 2 to 3 of " + probeStream,
		},
		"it ends one below them": {
			change: func(_ *testing.T, h *applyHarness) { h.fetch.endAt(2) },
			wants:  &statelog.LostRows{Stream: probeStream, From: 3, To: 3},
			says:   "record 3 of " + probeStream,
		},
		"it was written past them": {
			change: func(_ *testing.T, h *applyHarness) { h.fetch.rewrite(3, otherHistory) },
			wants:  &statelog.LostRows{Stream: probeStream, To: 3},
			says:   "records of " + probeStream + " up to 3",
		},
		"it was built again": {
			rebuilt: true,
			wants:   &statelog.LostRows{Stream: probeStream, To: 3},
			says:    "records of " + probeStream + " up to 3",
		},
		"it was trimmed past them since they diverged": {
			change: func(t *testing.T, h *applyHarness) {
				h.fetch.rewrite(3, otherHistory)
				if _, err := h.runner.VerifyCheckpoint(t.Context()); err != nil {
					t.Fatalf("VerifyCheckpoint: %v", err)
				}
				h.fetch.trimThrough(3)
			},
			wants: &statelog.LostRows{Stream: probeStream, To: 3},
			says:  "records of " + probeStream + " up to 3",
		},
		"it was trimmed past them": {
			change: func(_ *testing.T, h *applyHarness) { h.fetch.trimThrough(3) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := appliedThrough(t, 3)
			if tc.change != nil {
				tc.change(t, h)
			}
			cp, found, err := statelog.CheckpointOf(t.Context(), h.estate, probeStream)
			if err != nil || !found {
				t.Fatalf("read the checkpoint: %v (found %v)", err, found)
			}
			// The harness keys its rows to no stream; a node's are.
			created := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
			cp.KeyedTo = created
			if tc.rebuilt {
				created = created.Add(time.Hour)
			}
			first, last, err := h.fetch.Bounds(t.Context())
			if err != nil {
				t.Fatalf("read the log's ends: %v", err)
			}
			got, err := statelog.RowsTheLogLost(t.Context(), h.fetch, h.db, created,
				statelog.LogEnds{First: first, Last: last}, cp)
			if err != nil {
				t.Fatalf("RowsTheLogLost: %v", err)
			}
			if (got == nil) != (tc.wants == nil) || got != nil && *got != *tc.wants {
				t.Fatalf("RowsTheLogLost = %+v, want %+v", got, tc.wants)
			}
			if got != nil && got.String() != tc.says {
				t.Errorf("it says %q, want %q", got, tc.says)
			}
		})
	}
}

// ROWS PAST WHAT A REANCHOR KNEW OF are named from the first it didn't. One that names no
// position says nothing of where the others' end, and most of these rows may be on the
// log, so the line may not count them from the log's first record.
//
// Mutation: start one past whatever it named.
func TestRowsPastAReanchorThatNamesNoPositionStartNowhere(t *testing.T) {
	t.Parallel()
	at := statelog.Position{Stream: probeStream, Seq: 20}
	for weighed, says := range map[uint64]string{
		15: "records 16 to 20 of " + probeStream,
		19: "record 20 of " + probeStream,
		0:  "records of " + probeStream + " up to 20",
	} {
		if got := statelog.RowsPast(at, weighed).String(); got != says {
			t.Errorf("past %d it says %q, want %q", weighed, got, says)
		}
	}
}
