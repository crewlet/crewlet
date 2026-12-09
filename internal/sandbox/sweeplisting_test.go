//go:build unix

package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"
)

// unlistable is a backend whose boxes cannot be listed: a Kubernetes API that
// does not answer.
type unlistable struct{ *FakeProvider }

var errUnlistable = errors.New("the Kubernetes API did not answer")

func (unlistable) RunBoxes(context.Context) ([]HostBox, error)    { return nil, errUnlistable }
func (unlistable) CheckBoxes(context.Context) ([]CheckBox, error) { return nil, errUnlistable }

// A BACKEND THAT CANNOT LIST HOLDS BACK ONLY ITS OWN BOXES: the listing names its
// failure and still answers every other backend's boxes, and the host's sweep
// reclaims a local box no run names while the Kubernetes API does not answer.
//
// Mutation: return at the first lister's error (in HostBoxes, or in the sweep
// on any error), and the orphan outlives the pass.
func TestAnUnlistableBackendKeepsNoOtherBoxFromItsSweep(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	direct := newDirect(t)
	orphan := mustCreate(t, direct, Spec{TurnID: "t-gone", Placement: Direct})
	checked := mustCreate(t, direct, Spec{Check: "attempt-1", Placement: Direct})
	manager, err := NewManager(ManagerOptions{
		Providers:        map[Placement]Provider{Direct: direct, Kubernetes: unlistable{NewFakeProvider()}},
		Runners:          map[string]Runner{"claude-code": rig.runner},
		DefaultPlacement: Direct,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	boxes, err := manager.HostBoxes(t.Context())
	if !errors.Is(err, errUnlistable) {
		t.Errorf("HostBoxes = %v, want the Kubernetes API's failure named", err)
	}
	if !slices.Contains(boxes, HostBox{SandboxID: orphan.ID(), TurnID: "t-gone", Placement: Direct}) {
		t.Errorf("HostBoxes = %+v, want the local box listed beside the failure", boxes)
	}
	checks, err := manager.CheckBoxes(t.Context())
	if !errors.Is(err, errUnlistable) || len(checks) != 1 || checks[0].SandboxID != checked.ID() {
		t.Errorf("CheckBoxes = %+v, %v; want the local check box and the failure named", checks, err)
	}

	rig.manager = manager
	rig.current.Store(manager)
	rig.tick()
	if _, err := os.Stat(layoutOf(t, orphan).root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the local box no run names outlived the sweep while the Kubernetes API was unlistable: %v", err)
	}
}
