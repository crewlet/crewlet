package mailcheck_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
)

// weigh is how much of a question the texts take, with the lines around each.
func weigh(t *testing.T, given []email.Source) int {
	t.Helper()
	l := written(t, email.WhoOutsider, "Hello")
	l.Body.Sources = given
	_, behind, ok := strings.Cut(mailcheck.QuestionOut(token, l, "").User, "\n\nWhat the agent read, ")
	if !ok {
		t.Fatal("the question has no source")
	}
	return len(behind)
}

// WHAT IS SHOWN OF THE SOURCES IS WHAT THE EMAIL RESTS ON, whatever they are long: the
// place of each number, price, link and name of it, and where the engine saw it itself.
func TestThePlacesThatAnEmailRestsOnAreShown(t *testing.T) {
	t.Parallel()
	page := func(seed int, inside string) string {
		var b strings.Builder
		for i := range 4_000 {
			fmt.Fprintf(&b, "Line %d of page %d is about nothing that matters here, dated 2026-12-0%d.\n", 10_000+i, seed, i%9+1)
			if i == 2_000 {
				b.WriteString(inside + "\n")
			}
		}
		return b.String()
	}
	const text = "Hello,\n\nplan B costs €549, order 47110 is with Mr Novak, and https://example.com/terms has the rest. Yours, Maya"
	given := []email.Source{
		saw(page(1, "The price of plan B is 549 euros a month.")),
		claims(page(2, "I noted: plan B, 549 euros. Order 47110 is with Novak.")),
		saw(page(3, `{"order":47110,"state":"packed"}`)),
		saw(page(4, "Terms: https://example.com/terms")),
		saw(page(5, "The packer is Ivo Novak.")),
		saw(page(6, "Nothing at all.")),
	}
	shown := mailcheck.Passages(text, given)
	if got := weigh(t, shown); got > 30<<10 || got < 20<<10 {
		t.Errorf("%d bytes are shown of the sources", got)
	}
	for i, want := range map[int]string{
		1: "The price of plan B is 549 euros a month.",
		3: `{"order":47110,"state":"packed"}`,
		4: "Terms: https://example.com/terms",
		5: "The packer is Ivo Novak.",
	} {
		// Each place comes from the source that had it, with the lines around it.
		at := slices.IndexFunc(shown, func(s email.Source) bool { return s.Seen && strings.Contains(s.Text, want) })
		if at < 0 || !strings.Contains(shown[at].Text, fmt.Sprintf("of page %d is", i)) || !strings.Contains(shown[at].Text, "\n[...]\n") {
			t.Errorf("%q is not shown as a part of page %d", want, i)
		}
	}
	if again := mailcheck.Passages(text, shown); !slices.Equal(again, shown) {
		t.Error("what was selected is not what is selected again")
	}
}

// All of it is shown where there is room, and a source that nobody can read whole is still
// one: its parts are its own, in their order.
func TestTheSourcesKeepTheirWords(t *testing.T) {
	t.Parallel()
	few := []email.Source{saw("a"), claims(strings.Repeat("b", 20<<10)), saw("")}
	if got := mailcheck.Passages("49", few); !slices.Equal(got, few) {
		t.Error("sources that fit were changed")
	}
	if got := mailcheck.Passages("49", nil); len(got) != 0 {
		t.Errorf("no sources became %v", got)
	}
	for name, text := range map[string]string{
		"one line":             strings.Repeat("49 euros for a lamp, ", 5_000),
		"no space at all":      strings.Repeat("a", 60<<10),
		"signs of three bytes": strings.Repeat("价格", 20<<10),
		"no UTF-8":             strings.Repeat("\x80\xff", 30<<10),
		"many lines":           strings.Repeat("49\n", 30<<10),
	} {
		got := mailcheck.Passages("It costs 49 euros", []email.Source{saw(text), claims(text)})
		if weigh(t, got) > 30<<10 || len(got) == 0 {
			t.Fatalf("%s: %d texts of %d bytes", name, len(got), weigh(t, got))
		}
		for _, s := range got {
			rest := text
			for part := range strings.SplitSeq(s.Text, "\n[...]\n") {
				_, after, ok := strings.Cut(rest, part)
				if !ok || utf8.ValidString(text) && !utf8.ValidString(part) {
					t.Fatalf("%s: a part is not the source's: %.60q", name, part)
				}
				rest = after
			}
		}
	}
}

// Many small answers take room for the lines around them too, or a thousand of them would
// make a question of a hundred kilobytes.
func TestManySmallSourcesStayWithinTheRoom(t *testing.T) {
	t.Parallel()
	var given []email.Source
	for i := range 2_000 {
		given = append(given, claims(fmt.Sprintf("answer %d", i)))
	}
	shown := mailcheck.Passages("It is answer 1777.", given)
	if got := weigh(t, shown); got > 30<<10 || got < 25<<10 || !slices.Contains(shown, given[1777]) {
		t.Errorf("%d answers take %d bytes, and the one that is needed is among them: %v", len(shown), got, slices.Contains(shown, given[1777]))
	}
}

// A turn that worked for hours read eight megabytes, and its agent waits for the choice.
func BenchmarkPassages(b *testing.B) {
	random := rand.New(rand.NewPCG(1, 2))
	words := strings.Fields("the price of a lamp in plan B costs euros order for Novak with delivery until and 49 4711 2026-12-28T09:49:12Z example.com/terms")
	var given []email.Source
	for range 8 {
		var text strings.Builder
		for text.Len() < 1<<20 {
			text.WriteString(words[random.IntN(len(words))])
			text.WriteByte(" \n"[random.IntN(20)/19])
		}
		given = append(given, saw(text.String()))
	}
	b.SetBytes(8 << 20)
	for b.Loop() {
		mailcheck.Passages("Plan B costs €49 a month, order 4711 is with Mr Novak: https://example.com/terms", given)
	}
}
