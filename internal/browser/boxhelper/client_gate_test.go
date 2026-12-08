package boxhelper_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD WORDS A WITHHELD BROWSER AT THE HELPER'S OWN FIGURES: the Node.js
// and npm a box needs, and how long ensure is given, which a person reads off
// the box card and acts on, so a copy that drifted would send them to install
// a Node the helper refuses, or to wait out a bound the engine no longer keeps.
//
// Mutation: put 20 in contract/browser.ts's BROWSER_MIN_NODE_MAJOR, and this
// names it.
func TestTheDashboardWordsAWithheldBrowserAtTheHelpersFigures(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		engine int64
	}{
		{"BROWSER_MIN_NODE_MAJOR", boxhelper.MinNodeMajor},
		{"BROWSER_MIN_NPM_MAJOR", boxhelper.MinNPMMajor},
		{"BROWSER_ENSURE_TIMEOUT_MS", boxhelper.EnsureTimeout.Milliseconds()},
	} {
		raw, err := clientsource.Scalar(clientsource.Tree(t), c.name)
		if err != nil {
			t.Fatal(err)
		}
		client, err := strconv.ParseInt(strings.ReplaceAll(raw, "_", ""), 10, 64)
		switch {
		case err != nil:
			t.Errorf("contract/browser.ts's %s = %q is not a whole number: %v", c.name, raw, err)
		case client != c.engine:
			t.Errorf("contract/browser.ts's %s is %d and the box helper's is %d: change it to the "+
				"helper's", c.name, client, c.engine)
		}
	}
	if boxhelper.EnsureTimeout%time.Second != 0 {
		t.Errorf("ensure's bound is %v, which the dashboard words in whole seconds", boxhelper.EnsureTimeout)
	}
}
