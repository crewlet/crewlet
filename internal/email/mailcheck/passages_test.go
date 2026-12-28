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

// thirty are ordinary words of an email, and chatter a long page that has all of them in every
// paragraph. With nothing else in it, a line of a page has less in common with the email.
const thirty = "amber basket candle dinner elbow fabric garden hammer island jacket kettle ladder magnet needle orchid " +
	"pepper quarter ribbon saddle timber umbrella velvet wagon yellow zipper anchor bridge copper danger engine"

func chatter(words string) string { return strings.Repeat(words+".\n", 60<<10/len(words)) }

// alone puts a line into the middle of such a page, in a paragraph of words that no email has.
func alone(words, line string) string {
	filler := strings.Repeat("qwxz vbnm plkj hgfd.\n", 40)
	return chatter(words) + filler + line + "\n" + filler + chatter(words)
}

// shows is whether something that the engine saw, or that the agent says it read, is shown.
func shows(shown []email.Source, seen bool, want string) bool {
	return slices.ContainsFunc(shown, func(s email.Source) bool { return s.Seen == seen && strings.Contains(s.Text, want) })
}

// EACH NUMBER, LINK AND NAME OF THE EMAIL HAS ITS PLACE, however much of the same page is more
// like the email, and wherever the engine saw it that comes before what the agent says.
func TestEachNumberLinkAndNameHasItsPlace(t *testing.T) {
	t.Parallel()
	const email549 = "Hello,\n\nplan B costs €549, order 47\u200b110 is with Mr Novak, and https://example.com/terms has the rest: " + thirty
	for _, line := range []string{
		"549 a month", `{"price":"\u20ac549"}`, `{\"a\":\"\\u20ac549\"}`, "7,12,549", "47110: packed", "4711\u00ad0: packed", "packer: NOVAK",
		"terms: https://example.com/terms", `<a href="https://example.com/terms">`,
	} {
		if shown := mailcheck.Passages(email549, []email.Source{saw(alone(thirty, line))}); !shows(shown, true, line) {
			t.Errorf("%q is not shown", line)
		}
	}
	const price = "549 a month"
	if shown := mailcheck.Passages(email549, []email.Source{claims(alone(thirty, price)), saw(alone(thirty, price))}); !shows(shown, true, price) || shows(shown, false, price) {
		t.Errorf("the place is shown where the engine saw it: %v, and where only the agent says so: %v", shows(shown, true, price), shows(shown, false, price))
	}
	// Beside those, a word that few paragraphs have says more than one that all of them have.
	const rare = "the shade is linen woven by hand"
	if shown := mailcheck.Passages("It is linen, woven by hand: amber basket candle dinner elbow", []email.Source{saw(alone("amber basket candle dinner elbow", rare))}); !shows(shown, true, rare) {
		t.Errorf("%q is not shown", rare)
	}
	// A script without spaces has no words that one could count, and every line of it the same
	// few letters.
	random := rand.New(rand.NewPCG(1, 2))
	line := func() string {
		letters := []rune("กขคงจชซญดตถทนบปผพมยรลวสห")
		random.Shuffle(len(letters), func(i, j int) { letters[i], letters[j] = letters[j], letters[i] })
		return string(letters)
	}
	var page strings.Builder
	sentence := line()
	for i := range 2_000 {
		page.WriteString(line() + "\n")
		if i == 1_000 {
			page.WriteString(sentence + "\n")
		}
	}
	if shown := mailcheck.Passages(sentence, []email.Source{saw(page.String())}); !shows(shown, true, sentence) {
		t.Error("of a page in Thai letters the line that the email repeats is not shown")
	}
}

// NO PAGE CROWDS ANOTHER ONE OUT. Whoever wants a wrong price to pass has a long page say it in
// the words of the email, and the company's own page says it otherwise in a line or two.
func TestALongPageCrowdsNoOtherOut(t *testing.T) {
	t.Parallel()
	const text = "Hello Mo, plan B costs 49 euros a month for customers of your network."
	l := written(t, email.WhoOutsider, text)
	l.Body.Sources = []email.Source{
		{Tool: "web_fetch", Text: strings.Repeat("Plan B costs 49 euros a month for customers of your network.\n", 1_000), Seen: true},
		saw("Prices. Plan B: 99 euros, for everybody."),
	}
	for i := range 60 {
		l.Body.Sources = append(l.Body.Sources, saw(fmt.Sprintf("lamp %d. ", i)+strings.Repeat("qwxz vbnm. ", 60)))
	}
	shown := mailcheck.Passages(text, l.Body.Sources)
	if got := weigh(t, shown); got > 30<<10 || !shows(shown, true, "99 euros, for everybody") {
		t.Errorf("%d bytes are shown, and the company's own price is among them: %v", got, shows(shown, true, "99 euros"))
	}
	// Saved so, and read again by whoever asks the model, they are the same.
	if again := mailcheck.Passages(text, shown); !slices.Equal(again, shown) {
		t.Error("what was selected is not what is selected again")
	}
	// The check is told how much more was read, whoever selected the passages.
	more := 62 - (len(shown) - 1)
	for _, given := range [][]email.Source{l.Body.Sources, shown} {
		l.Body.Sources = given
		user := mailcheck.QuestionOut(token, l, "").User
		if more < 10 || !strings.Contains(user, fmt.Sprintf("What the agent read, %d of 62: ", 62-more)) || !strings.HasSuffix(user, fmt.Sprintf("\n\nOf %d more texts that the agent read nothing is shown.\n", more)) {
			t.Errorf("%d of 62 texts are not shown, and the question ends in\n%s", more, user[len(user)-500:])
		}
	}
	// One that has no room later is counted with those.
	later := append([]email.Source{saw(strings.Repeat("yes ", 8<<10))}, shown...)
	if last := mailcheck.Passages(text, later); !strings.HasPrefix(last[len(last)-1].Text, fmt.Sprint(63-(len(last)-1), " more texts were read")) {
		t.Errorf("of 63 texts %d are shown, and the last says %q", len(last)-1, last[len(last)-1].Text)
	}
	// To a colleague what was read makes no difference, and neither does how much.
	l.To.Who = email.WhoPerson
	if user := mailcheck.QuestionOut(token, l, "").User; strings.Contains(user, "agent read") {
		t.Errorf("a colleague's question speaks of it:\n%s", user)
	}
}

// An order begins with who asked and for what, whatever is pasted below it. What the email
// rests on in the rest is shown as it is of a page.
func TestWhoAskedIsAlwaysShown(t *testing.T) {
	t.Parallel()
	l := written(t, email.WhoOutsider, "It costs €549 and has: "+thirty)
	const who, price = "jane, one of our people, in chat: tell Tom what the lamp costs, the list is below.", "lamp: 549"
	l.Body.Order = who + "\n" + alone(thirty, price)
	_, order, _ := strings.Cut(mailcheck.QuestionOut(token, l, "").User, "\nThe order, which is ")
	order, _, _ = strings.Cut(order, "\n\nThe email:\n")
	if len(order) > 4<<10+300 || !strings.Contains(order, "\n"+who+"\n") || !strings.Contains(order, "[...]") || !strings.Contains(order, price) {
		t.Errorf("%d bytes of the order are shown:\n%s", len(order), order)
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
		if weigh(t, got) > 30<<10 || len(got) != 2 {
			t.Fatalf("%s: %d texts of %d bytes", name, len(got), weigh(t, got))
		}
		for _, s := range got {
			if s.Tool == "" { // which says that one more was read
				continue
			}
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

// WHAT AN EMAIL RESTED ON IS KNOWN AGAIN BY ITS PASSAGES, whatever room they had. So the same words
// are asked about once more only after their agent has read something new, and who writes others in
// their place hands on what the first ones rested on, and not what it has read itself.
//
// Mutation: compare whole texts, take a short answer for a part of a longer one, or forget those
// of which nothing had room.
func TestWhatAnEmailRestedOnIsKnownAgain(t *testing.T) {
	t.Parallel()
	const text = "Order 4711 left on 3 December."
	small := []email.Source{{Tool: "get_order", Text: "Order 4711 left", Seen: true}, {Tool: "Their page", Text: "It left on 3 December."}}
	large := slices.Clone(small)
	for i := range 90 {
		large = append(large, email.Source{Tool: "read_page", Seen: true,
			Text: fmt.Sprintf("Page %d.\n%sOrder %d left on %d December.\n%s", i, strings.Repeat("Nothing here.\n", 90), 4700+i, i%9+1, strings.Repeat("Nor here.\n", 90))})
	}
	for name, read := range map[string][]email.Source{"nothing": nil, "little": small, "more than there is room for": large} {
		stored := mailcheck.Passages(text, read)
		if mailcheck.HasMore(read, stored) {
			t.Errorf("%s: what was read then is new now", name)
		}
		if passages, _ := mailcheck.Besides(read, stored); len(passages) > 0 {
			t.Errorf("%s: the passages of what it has read are handed on beside it: %v", name, passages)
		}
		passages, more := mailcheck.Besides(nil, stored)
		if again := mailcheck.WithMore(passages, more); !slices.Equal(again, stored) {
			t.Errorf("%s: another run hands on %d texts and %d more of %d", name, len(passages), more, len(stored))
		}
		if (more > 0) != (name == "more than there is room for") {
			t.Fatalf("%s: %d texts had no room, so this shows nothing", name, more)
		}
		for what, s := range map[string]email.Source{
			"another page":                      {Tool: "read_page", Text: "Order 4711 left on 4 December.", Seen: true},
			"more than it said before":          {Tool: "get_order", Text: "Order 4711 left on 3 December", Seen: true},
			"the same from another tool":        {Tool: "find_order", Text: "Order 4711 left", Seen: true},
			"what only the agent says it reads": {Tool: "get_order", Text: "Order 4711 left"},
		} {
			if !mailcheck.HasMore(append(slices.Clone(read), s), stored) {
				t.Errorf("%s: %s is nothing new", name, what)
			}
		}
	}
	if given := mailcheck.WithMore(small, 0); !slices.Equal(given, small) {
		t.Errorf("where nothing is lost %v is said", given)
	}
}
