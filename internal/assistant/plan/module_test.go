package plan_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// shop is a connection to a made-up module whose form is form, and whose one step
// at the vendor says said.
func shop(said string, form ...setup.Requirement) plan.Input {
	return plan.Input{ID: uuid.New(), Setup: plan.Setup{Kind: "shop", Requirements: form,
		Module:  &plan.Module{Name: "shop", Title: "Acme Shop"},
		Prepare: []setup.Step{{ID: "setup-1", Text: vendortext.Plain(said)}}}}
}

// A MODULE'S WORDS ARE READ WITH THEIR BLANKS FILLED. They leave a place for an
// answer of the form, which fills it as it is typed; a plan is read beside no form,
// so it says the answer, or what the form calls it while there is none, and never
// what a secret holds.
func TestAModulesWordsAreFilledFromItsForm(t *testing.T) {
	t.Parallel()
	region := func(stored string) setup.Requirement {
		return setup.Requirement{Field: "region", Label: "Region", Kind: setup.KindChoice, Default: "eu", Stored: stored,
			Choices: []setup.Choice{{Value: "eu", Label: "Europe", With: map[string]string{"page": "keys-eu"}},
				{Value: "us", Label: "United States", With: map[string]string{"page": "keys-us"}}}}
	}
	account := func(stored, effective string) setup.Requirement {
		return setup.Requirement{Field: "account", Label: "Account name", Kind: setup.KindText, Required: true,
			Stored: stored, Effective: effective}
	}
	key := setup.Requirement{Field: "key", Label: "API key", Kind: setup.KindSecret, Required: true, Stored: "sk-1"}
	for name, tc := range map[string]struct {
		said, want string
		form       []setup.Requirement
	}{
		"an answer":                {"Open {account}.", "Open acme.", []setup.Requirement{account("acme", "")}},
		"none yet":                 {"Open {account}.", "Open the account name.", []setup.Requirement{account("", "")}},
		"a default":                {"Pick {region}.", "Pick eu.", []setup.Requirement{region("")}},
		"what a choice stands for": {"Open {region.page}.", "Open keys-us.", []setup.Requirement{region("us")}},
		"what the default does":    {"Open {region.page}.", "Open keys-eu.", []setup.Requirement{region("")}},
		"a variable that resolves": {"Open {account}.", "Open acme.", []setup.Requirement{account("${SHOP}", "acme")}},
		"one that doesn't":         {"Open {account}.", "Open the account name.", []setup.Requirement{account("${SHOP}", "")}},
		"a secret":                 {"Copy {key}.", "Copy the API key.", []setup.Requirement{key}},
	} {
		s, ok := plan.Step(plan.Build(shop(tc.said, tc.form...)), "guide-setup-1")
		if !ok || s.Title != tc.want {
			t.Errorf("%s: %q reads %q, want %q", name, tc.said, s.Title, tc.want)
		}
	}
}

// A MODULE THAT ASKS NOTHING IS STILL CONNECTED BY A STEP, the save of which module
// the connection is of, which Ask Crewlet proposes and nobody has to type.
func TestAModuleThatAsksNothingIsConnectedByAStep(t *testing.T) {
	t.Parallel()
	of := setup.Requirement{Field: "connection.module", Label: "Module", Kind: setup.KindText, Hidden: true, Connect: true,
		Default: "shop"}
	optional := setup.Requirement{Field: "country", Label: "Country", Kind: setup.KindText}
	s, ok := plan.Step(plan.Build(shop("Open an account.", of, optional)), "connection.module")
	if !ok || s.Title != "Connect Acme Shop" || s.Kind != wire.PlanChangeStep || s.State != wire.PlanWaiting ||
		s.Change == nil || s.Change.Tool != plan.SetupStepTool || s.Value != "shop" {
		t.Errorf("the step that connects it is %+v", s)
	}
	if _, asked := plan.Step(plan.Build(shop("Open an account.", of, optional)), "country"); asked {
		t.Error("an answer a person may leave is a step")
	}

	// WITH SOMETHING TO FILL IN, the save that fills it names the module too.
	key := setup.Requirement{Field: "key", Label: "API key", Kind: setup.KindSecret, Required: true, Connect: true}
	card := plan.Build(shop("Open an account.", of, key))
	if _, twice := plan.Step(card, "connection.module"); twice {
		t.Errorf("a module that asks for a key is connected twice: %s", states(card))
	}
}
