package module

import (
	"slices"
	"strings"
	"testing"
)

// form is the company's half of a definition with one setting of every kind.
func form(t *testing.T) *Party {
	t.Helper()
	return &mustParse(t, tracker(t)).Company
}

// asking is a form of one setting.
func asking(s Setting) *Party {
	s.Name, s.Label = "it", "It"
	return &Party{Settings: []Setting{s}}
}

// TestAnAnswerIsHeldToItsQuestion holds each kind of setting to what it takes,
// and the words to naming the setting and what to write instead.
func TestAnAnswerIsHeldToItsQuestion(t *testing.T) {
	shape := form(t).Settings[0].Shape
	if shape == nil {
		t.Fatal("the tracker's workspace has no shape, so the case below holds nothing")
	}
	company := Answered{
		Agent: func(handle string) bool { return handle == "ada" },
		Later: func(text string) bool { return strings.HasPrefix(text, "${") },
	}
	for _, c := range []struct {
		setting Setting
		answer  any
		says    string
	}{
		{Setting{Kind: SettingText}, "a word", ""},
		{Setting{Kind: SettingText}, 7, "in quotes"},
		{Setting{Kind: SettingText}, true, "in quotes"},
		{Setting{Kind: SettingText}, map[string]any{}, "in quotes"},
		{Setting{Kind: SettingText}, " a word", "a space"},
		{Setting{Kind: SettingText}, "a\nword", "one line"},
		{Setting{Kind: SettingText, Shape: shape}, "acme", ""},
		{Setting{Kind: SettingText, Shape: shape}, "Acme", shape.Says},
		{Setting{Kind: SettingText, Shape: shape}, "${WORKSPACE}", ""},
		{Setting{Kind: SettingSecret}, "-----BEGIN\nEND-----", ""},
		{Setting{Kind: SettingSecret}, "key ", "a space"},
		{Setting{Kind: SettingURL}, "https://example.com/base", ""},
		{Setting{Kind: SettingURL}, "example.com", "no address"},
		{Setting{Kind: SettingURL}, "https://example.com?x=1", "more than an address"},
		{Setting{Kind: SettingEmail}, "ada@example.com", ""},
		{Setting{Kind: SettingEmail}, "Ada <ada@example.com>", "no email address"},
		{Setting{Kind: SettingChoice, Options: []Option{{Value: "eu"}, {Value: "us"}}}, "eu", ""},
		{Setting{Kind: SettingChoice, Options: []Option{{Value: "eu"}, {Value: "us"}}}, "asia", `"eu" or "us", and not "asia"`},
		{Setting{Kind: SettingAgent}, "ada", ""},
		{Setting{Kind: SettingAgent}, "bob", "no agent"},
		{Setting{Kind: SettingAgent, None: "Nobody"}, NoAgent, ""},
		{Setting{Kind: SettingAgent, None: "Nobody"}, "bob", "no agent"},
		{Setting{Kind: SettingAgent}, NoAgent, "no agent"},
		{Setting{Kind: SettingToggle}, false, ""},
		{Setting{Kind: SettingToggle}, "true", "without quotes"},
		{Setting{Kind: SettingList}, []any{"a", "b"}, ""},
		{Setting{Kind: SettingList}, "a", "a list"},
		{Setting{Kind: SettingList}, []any{"a", 2}, "number 2"},
		{Setting{Kind: SettingList}, []any{""}, "number 1"},
		{Setting{Kind: SettingList, Shape: shape}, []any{"acme", "Acme"}, `"Acme"`},
		// SEVERAL IN ONE LINE are told apart where each would do, and only there.
		{Setting{Kind: SettingList, Shape: shape}, []any{"acme, globex"}, `"acme, globex", which is 2 entries: give each a line of its own`},
		{Setting{Kind: SettingList, Shape: shape}, []any{"acme globex initech"}, "is 3 entries"},
		{Setting{Kind: SettingList, Shape: shape}, []any{"acme, Globex"}, shape.Says},
		// Nothing is no wrong answer, whatever the kind.
		{Setting{Kind: SettingURL}, "", ""},
		{Setting{Kind: SettingList}, nil, ""},
		{Setting{Kind: SettingToggle}, nil, ""},
	} {
		company.Values = map[string]any{"it": c.answer}
		faults := asking(c.setting).Judge(company)
		switch {
		case c.says == "" && len(faults) > 0:
			t.Errorf("%s answered with %v is refused: %+v", c.setting.Kind, c.answer, faults)
		case c.says != "" && (len(faults) != 1 || faults[0].Setting != "it" ||
			!strings.HasPrefix(faults[0].Says, "It ") || !strings.Contains(faults[0].Says, c.says)):
			t.Errorf("%s answered with %v says %+v, want one that says %q", c.setting.Kind, c.answer, faults, c.says)
		}
	}
}

// TestAnAnswerNobodyAskedForIsRefused holds that a name no question has is
// refused with the names there are, and a secret where none is kept.
func TestAnAnswerNobodyAskedForIsRefused(t *testing.T) {
	p := form(t)
	faults := p.Judge(Answered{Values: map[string]any{"workspce": "acme", "api_key": "k"}})
	if len(faults) != 1 || faults[0].Setting != "workspce" || !strings.Contains(faults[0].Says, `"workspace", "api_key", "plan", "region", "audit_key" and "triage"`) {
		t.Errorf("a misspelt setting says %+v", faults)
	}
	faults = p.Judge(Answered{Values: map[string]any{"workspce": "acme", "api_key": "k"}, NoSecrets: true})
	if len(faults) != 2 || faults[0].Setting != "api_key" || !strings.Contains(faults[0].Says, "sealed") ||
		strings.Contains(faults[1].Says, "api_key") {
		t.Errorf("a secret where none is kept says %+v", faults)
	}
	if faults = (&Party{}).Judge(Answered{Values: map[string]any{"any": 1}}); len(faults) != 1 || !strings.Contains(faults[0].Says, "nothing") {
		t.Errorf("an answer to an empty form says %+v", faults)
	}
}

// TestWhatIsLeftToAnswer holds that only a question that is asked, has no
// answer and no default is left, in the form's order.
func TestWhatIsLeftToAnswer(t *testing.T) {
	p := form(t)
	for _, c := range []struct {
		answers map[string]any
		left    []string
	}{
		{nil, []string{"workspace", "api_key"}},
		{map[string]any{"workspace": "", "api_key": "k"}, []string{"workspace"}},
		{map[string]any{"workspace": "acme", "api_key": "k"}, nil},
		{map[string]any{"workspace": "acme", "api_key": "k", "plan": "enterprise"}, []string{"audit_key"}},
		{map[string]any{"workspace": "acme", "api_key": "k", "plan": "enterprise", "audit_key": "a"}, nil},
		// No longer offered: answered, and wrongly, which Judge says.
		{map[string]any{"workspace": "acme", "api_key": "k", "region": "asia"}, nil},
		{map[string]any{"workspace": "acme", "api_key": "k", "plan": "free"}, nil},
	} {
		var left []string
		for _, s := range p.Unanswered(c.answers) {
			left = append(left, s.Name)
		}
		if !slices.Equal(left, c.left) {
			t.Errorf("%v leaves %q, want %q", c.answers, left, c.left)
		}
	}
	toggle := Party{Settings: []Setting{{Name: "on", Kind: SettingToggle}}}
	if left := toggle.Unanswered(nil); len(left) > 0 {
		t.Errorf("a toggle nobody touched is off, and is left to answer: %+v", left)
	}
}
