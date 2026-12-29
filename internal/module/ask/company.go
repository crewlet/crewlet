package ask

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
)

const (
	// companyWithin bounds a pass's question, which the agents' own follow in the
	// four minutes of a pass ([setup.PassDeadline]).
	companyWithin = 2 * time.Minute

	// testWithin bounds one that only looks. A form's own Test ends before
	// ([setup.VerifyBudget]).
	testWithin = time.Minute
)

// CompanyQuestion asks whether what the company gave works, and what is left for a
// person to do at the vendor.
type CompanyQuestion struct {
	Question

	// Test says that this only looks: a person tries what stands in the form, or
	// wants to know how things are now. Nothing may change, and nothing is kept.
	Test bool `json:"test"`
}

// CompanyAnswer is what the program found. An empty one says that all is well.
type CompanyAnswer struct {
	// Refused is why nothing works, where that is so.
	Refused *Refused `json:"refused,omitempty"`

	// Ends is when what the engine signs in with stops working, where the vendor
	// says so.
	Ends time.Time `json:"ends,omitzero"`

	// Keep are the ids and names it found, by the definition's name for each. A
	// secret is never among them: the request that brings one says so.
	Keep map[string]string `json:"keep,omitempty"`

	// Facts are what a person reads beside a test that passed.
	Facts []Fact `json:"facts,omitempty"`

	// Found is what somebody has to see to although it works.
	Found []Found `json:"found,omitempty"`

	// Heard is what the run heard of the vendor.
	Heard Heard `json:"-"`
}

// Fact is one thing the program read, as a label and its value.
type Fact struct {
	Label string `json:"label" untrusted:"name"`
	Value string `json:"value" untrusted:"fence"`
}

// Found is one thing a person has to see to.
type Found struct {
	// Kind is one of [Kinds].
	Kind integration.FindingKind `json:"kind"`

	// Title is a few words, and Said the sentence.
	Title string `json:"title" untrusted:"name"`
	Said  string `json:"said" untrusted:"fence"`

	// Remedy is what to do about it, and URL where.
	Remedy string `json:"remedy,omitempty" untrusted:"fence"`
	URL    string `json:"url,omitempty" untrusted:"name"`

	// About is the setting it is about, and empty for the connection.
	About string `json:"about,omitempty"`
}

// Kinds are the kinds of finding a program may name. The others say something only
// the engine knows, or have a place of their own in an answer.
var Kinds = []integration.FindingKind{
	integration.FindingApprovalRequired, integration.FindingGrantShort, integration.FindingGrantExcess,
	integration.FindingLevelUnavailable, integration.FindingRegistrationOrphaned, integration.FindingCoveragePartial,
}

// The bounds of an answer, which a card and a line under a form have room for.
const (
	maxFacts = 8
	maxFound = 20
	maxTitle = 80
	maxFact  = 200
)

// Company has the program look at what the company gave. keep seals what it finds, and
// is nil for a look that may change nothing.
func (a *Asker) Company(ctx context.Context, keep Keeper) (*CompanyAnswer, error) {
	may := allowed{writes: true, keep: keep, within: companyWithin}
	if keep == nil {
		may = allowed{within: testWithin}
	}
	asked, err := a.question(ctx, DoCompany, may.within)
	if err != nil {
		return nil, err
	}
	answer := &CompanyAnswer{}
	may.heard = &answer.Heard
	if err := a.ask(ctx, DoCompany, may, CompanyQuestion{Question: asked, Test: keep == nil}, answer); err != nil {
		return nil, err
	}
	if keep == nil {
		return answer, nil
	}
	if err := a.seal(ctx, keep, "", answer.Keep); err != nil {
		return nil, err
	}
	return answer, nil
}

// seal keeps the ids and names of an answer: agent's, or the company's where none is
// named.
//
// THEY ARE OF WHAT HAPPENED AT THE VENDOR BY NOW, whatever becomes of whoever asked, so the
// sealing lasts past that.
func (a *Asker) seal(ctx context.Context, keep Keeper, agent string, of map[string]string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sealing)
	defer cancel()
	for _, name := range slices.Sorted(maps.Keys(of)) {
		if err := keep(ctx, agent, name, of[name]); err != nil {
			return fmt.Errorf("%s: keeping %s: %w", a.Connection, name, err)
		}
	}
	return nil
}

func (c *CompanyAnswer) judge(d *module.Definition) error {
	if err := judgeKept(d, module.AddressCompany, c.Keep); err != nil {
		return err
	}
	if len(c.Facts) > maxFacts {
		return fmt.Errorf("has more than %d facts", maxFacts)
	}
	if c.Refused != nil {
		if err := c.Refused.judge(); err != nil {
			return err
		}
	}
	for i := range c.Facts {
		f := &c.Facts[i]
		f.Label, f.Value = said(f.Label, maxTitle), said(f.Value, maxFact)
	}
	return judgeFound(d, c.Found, Kinds)
}

// judgeKept holds what an answer keeps to the values that the program brings: the
// company's, or an agent's own.
func judgeKept(d *module.Definition, of module.Address, keep map[string]string) error {
	whose := map[module.Address]string{module.AddressCompany: "the company's", module.AddressAgent: "an agent's"}[of]
	for name, value := range keep {
		_, kept := d.Find(string(of) + "." + name)
		switch {
		case kept == nil || kept.Name != name || kept.By != module.ByProgram:
			return fmt.Errorf("keeps %q, which is no value of %s the program brings", name, whose)
		case kept.Secret:
			return fmt.Errorf("holds %q, a secret: the request that brings it says so under keeps", name)
		case value == "" || len(value) > maxAddress || said(value, maxAddress) != value:
			return fmt.Errorf("keeps no id or name under %q", name)
		}
	}
	return nil
}

// judgeFound holds what a program found to these kinds and to the company's settings,
// and makes its words fit to be shown.
func judgeFound(d *module.Definition, found []Found, kinds []integration.FindingKind) error {
	if len(found) > maxFound {
		return fmt.Errorf("finds more than %d things", maxFound)
	}
	for i := range found {
		f := &found[i]
		if !slices.Contains(kinds, f.Kind) {
			return fmt.Errorf("finds something of the kind %q, which is none this question asks for", f.Kind)
		}
		if setting, _ := d.Find("company." + f.About); f.About != "" && (setting == nil || setting.Name != f.About) {
			return fmt.Errorf("finds something about %q, which is no setting of the company's", f.About)
		}
		f.Title, f.Said, f.Remedy, f.URL = said(f.Title, maxTitle), said(f.Said, maxSaid), said(f.Remedy, maxSaid), link(f.URL)
		if f.Title == "" || f.Said == "" {
			return errors.New("finds something without a title, or without a sentence about it")
		}
	}
	return nil
}
