package ask

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// TestATextToRunIsWrittenWithoutARequest holds what a program is told for it, that it may
// ask nobody anything meanwhile, and what is no text: a person runs it on sight, so it holds
// nothing that a command somebody approves may not ([unseen.ConcealsInCode]).
func TestATextToRunIsWrittenWithoutARequest(t *testing.T) {
	b := benchOf(t, []byte(moduletest.Cloud))
	b.stored = map[string]any{"company.slug": "acme", "company.region": "eu-1", "company.anchor": "acme:42:anchor/ab1"}
	setting := b.Definition.Runs()[0]
	draw := func(answer any) (*DrawAnswer, error) {
		b.program["draw"] = func(context.Context, asktest.Question) (any, error) { return answer, nil }
		return b.Draw(t.Context(), setting)
	}
	var raw json.RawMessage
	var none error
	b.program["draw"] = func(ctx context.Context, q asktest.Question) (any, error) {
		raw = q.Raw
		_, none = q.Get(ctx, "https://tokens.cloud.example/me", "nobody")
		return map[string]any{"text": "run\tthis\n"}, nil
	}
	got, err := b.Draw(t.Context(), setting)
	if err != nil || got.Text != "run\tthis\n" {
		t.Fatalf("the text is %+v, %v", got, err)
	}
	same(t, "the question", raw, `{"do":"draw","now":"2026-12-27T05:00:00Z","until":"2026-12-27T05:00:10Z","module":{"name":"cloud","version":"1.0.0"},
		"connection":"meter_eu","company":{"slug":"acme","region":"eu-1","region.tools":"eu-1","region.end":"cloud.example"},"setting":"anchor"}`)
	if _, refused := errors.AsType[protocol.Refusal](none); !refused || b.requests() != "" {
		t.Errorf("a request meanwhile says %v, and the vendor got %s", none, b.requests())
	}
	if got, err := draw(map[string]any{"refused": map[string]any{"said": "Type a\nshort name."}}); err != nil || got.Refused == nil || got.Refused.Said != "Type a short name." || got.Text != "" {
		t.Errorf("what it needs first is %+v, %v", got, err)
	}
	for name, c := range map[string]struct{ answer, want any }{
		"nothing":           {map[string]any{}, "neither a text nor why there is none"},
		"both":              {map[string]any{"text": "a", "refused": map[string]any{"said": "b"}}, "or both"},
		"far too much":      {map[string]any{"text": strings.Repeat("a", maxDrawn+1)}, "is the most"},
		"what is not seen":  {map[string]any{"text": "echo a\u202e"}, "nobody can see"},
		"a line that hides": {map[string]any{"text": "rm -rf /\recho hello"}, "nobody can see"},

		"a line break of Unicode's": {map[string]any{"text": "true\u2028rm -rf /"}, "nobody can see"},
		"a filler":                  {map[string]any{"text": "echo a\u3164"}, "nobody can see"},
		"a way to draw no sign has": {map[string]any{"text": "echo a\ufe00"}, "nobody can see"},
		"one of the later ones":     {map[string]any{"text": "echo a\U000e0100"}, "nobody can see"},
		"a joiner of marks":         {map[string]any{"text": "echo a\u034fb"}, "nobody can see"},
		"a blank that is no space":  {map[string]any{"text": "echo a\u00a0# ; rm -rf /"}, "no space"},
	} {
		if _, err := draw(c.answer); !strings.Contains(failed(t, err).Why, c.want.(string)) {
			t.Errorf("%s says %v, want %q", name, err, c.want)
		}
	}
}
