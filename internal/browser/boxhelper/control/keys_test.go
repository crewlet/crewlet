package control_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// shortcutPage is a browser_evaluate function that lays out a textarea #notes
// at 20, 20, which it focuses, and a button #mark at 400, 20: each key but a
// modifier that goes down on the page is kept as its key, code and location,
// and a press on #mark beacons them, a line each, and #notes's value.
const shortcutPage = `() => {
	document.body.innerHTML = '<textarea id=notes style="position:absolute;left:20px;top:20px;width:300px;' +
		'height:80px"></textarea><button id=mark style="position:absolute;left:400px;top:20px;width:80px;' +
		'height:30px">mark</button>'
	const heard = []
	addEventListener('keydown', (e) => ['Alt', 'Control', 'Meta', 'Shift'].includes(e.key) ||
		heard.push(e.key + '|' + e.code + '|' + e.location), true)
	const notes = document.getElementById('notes')
	document.getElementById('mark').addEventListener('mousedown', () =>
		fetch('/beacon/keys-' + encodeURIComponent(heard.join('\n')) + '-' + encodeURIComponent(notes.value)))
	notes.focus()
	return 'armed'
}`

// EACH KEY A SHORTCUT NAMES REACHES THE PAGE BEARING ITS CHARACTERS: every key
// the route names but a letter's or a digit's, pressed under Control, Control
// and Shift, Alt, and Meta, reaches the page as that key at its place, the
// keypad's at the keypad's, its key the character contract/browser.ts's
// BROWSER_KEY_CHARACTERS names for it (the second under Shift where it names
// two), and types nothing into the field in focus; and the table names those
// keys and no other, so the capture sends a shortcut on a character by the
// key a page reads it on. On each pin with its Node.
//
// Mutations, each red: drop Slash from input.mjs's KEY_CODES; name "\\|" for
// Slash in BROWSER_KEY_CHARACTERS, or leave NumpadAdd out of it.
func TestEachKeyAShortcutNamesReachesThePageBearingItsCharacters(t *testing.T) {
	body, err := clientsource.Literal(clientsource.Tree(t), "BROWSER_KEY_CHARACTERS")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := clientsource.Keys(body)
	if err != nil {
		t.Fatal(err)
	}
	var punctuation []string
	for _, code := range browser.KeyCodes() {
		if c := string(code); !strings.HasPrefix(c, "Key") && !strings.HasPrefix(c, "Digit") {
			punctuation = append(punctuation, c)
		}
	}
	if got, want := slices.Sorted(slices.Values(keys)), slices.Sorted(slices.Values(punctuation)); !slices.Equal(got,
		want) {
		t.Fatalf("contract/browser.ts's BROWSER_KEY_CHARACTERS names %q, and the route's keys but the letters' and "+
			"digits' are %q: name each once", got, want)
	}
	control, shift := browser.ModifierControl, browser.ModifierShift
	held := [][]browser.Modifier{{control}, {control, shift}, {browser.ModifierAlt}, {browser.ModifierMeta}}
	var heard []string
	for _, mods := range held {
		for _, key := range keys {
			types := []rune(strings.Join(clientsource.Field(body, key), ""))
			if len(types) < 1 || len(types) > 2 {
				t.Fatalf("BROWSER_KEY_CHARACTERS names %q for %s, want what it types, then under Shift", string(types),
					key)
			}
			char := types[0]
			if slices.Contains(mods, shift) {
				char = types[len(types)-1]
			}
			location := 0
			if strings.HasPrefix(key, "Numpad") {
				location = 3
			}
			heard = append(heard, fmt.Sprintf("%c|%s|%d", char, key, location))
		}
	}
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": shortcutPage}), "the field")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		for _, mods := range held {
			events := make([]browser.Event, len(keys))
			for i, key := range keys {
				events[i] = browser.Event{Kind: browser.EventKey, Action: string(browser.KeyPress),
					Code: browser.KeyCode(key), Modifiers: mods}
			}
			ok(t, fmt.Sprintf("each key under %v", mods), c.apply(t, f, events...), len(events))
		}
		ok(t, "a press on #mark", c.apply(t, f, clickAt(440, 35)), 1)
		if got, want := c.page.Beacons(1)[0], "keys-"+strings.Join(heard, "\n")+"-"; got != want {
			t.Errorf("the page heard, and #notes holds after the dash,\n%s\nwant\n%s", got, want)
		}
	})
}
