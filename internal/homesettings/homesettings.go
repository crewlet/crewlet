// Package homesettings takes a run's own entries out of a settings file of a
// box's home, and leaves in it what somebody changed there during the run ([Back]).
//
// THREE TEXTS DECIDE, never a mark in the file, since every harness reads its
// settings whole and some refuse a key they don't know: the home's own as it is
// held, the file as a launch wrote it, and the file as it stands now. Entry by
// entry, WHAT STILL READS AS WE WROTE IT IS OURS, and the home's own comes back
// there; WHAT READS OTHERWISE WAS SET BY SOMEBODY, and stays, whether or not the
// home had one. A removal stays too, but where the entry removed was the run's:
// what it had displaced comes back.
//
// FOUR KINDS OF CHANGE DON'T MAKE AN ENTRY SOMEBODY'S. A server is one entry, and
// one that still leads into the run ([Run.Servers]) would be left standing for a run
// that is over; a text somebody edited inside the run's words is no longer to be
// told apart ([Run.Appended]); both give the home's own back, and are named
// ([Result.Dropped]). What trusts a directory of the run's ([Run.Dirs]) would have a
// later session load that checkout's own settings unasked, and what a harness saves
// for the run by itself ([Run.Harness]) nobody set.
//
// THE HOME'S OWN TEXT IS EDITED, not written anew: its comments and layout stay,
// which a launch that encoded the file again had already dropped from it. What an
// edit reached is read back and held to the values meant; an edit this package can't
// place, or whose text reads otherwise, is not guessed at: the values are encoded
// whole, right all the same, and the comments are said to be gone.
//
// The note helper runs it in the box, whose builds stay small: it imports the TOML
// reader and the standard library alone.
package homesettings

import (
	"bytes"
	"errors"
	"fmt"
)

// Form is how a settings file is written.
type Form string

const (
	// TOML is a config.toml (Codex, Grok Build).
	TOML Form = "toml"
	// JSON is a JSON object (Kimi Code, Muse Code).
	JSON Form = "json"
	// JSONC is one that may hold comments and a comma after the last entry
	// (Copilot).
	JSONC Form = "jsonc"
)

// Valid reports whether f is a form this package reads.
func (f Form) Valid() bool { return f == TOML || f == JSON || f == JSONC }

// Text is a settings file's bytes, or that there is no file.
type Text struct {
	Bytes  []byte
	Exists bool
}

// Run is what [Back] knows of the run beside the three texts.
type Run struct {
	Form Form
	// Dirs is the run's own directories, its box's home first among them.
	Dirs []string
	// Resolve follows a path's links, as far as it stands; nil reads it as
	// written.
	Resolve func(string) string
	// Servers is the key the MCP servers stand under, each one entry; "" for none.
	Servers string
	// Harness reports whether the harness itself saves value at path for a run.
	Harness func(path []string, value any) bool
	// Appended names the text settings the launch adds the run's own text to, after
	// the home's and an empty line, by path. There the run's text goes and the rest
	// stays.
	Appended [][]string
	// Added names the lists the launch adds entries of the run's own to, by path,
	// a last "*" for every key of a table. There those entries go and the rest stay.
	Added [][]string
	// SameKey is the one spelling of such a "*" key that the harness reads in
	// several, whose lists the launch lays together under one; nil for none.
	SameKey func(string) string
}

// Texts are the texts [Back] decides by. From is the home's own as the launch
// that wrote Launched had it: what else Launched holds is that run's. Home is the
// home's own as it is held now, which holds what an earlier look found changed.
type Texts struct{ Home, From, Launched, Now Text }

// Result is what [Back] answers: the file as it is to stand, whether the
// comments of the text it was made from are lost, and the entries somebody
// changed whose change is not kept, by path.
type Result struct {
	Text
	CommentsLost bool
	Dropped      []string
}

// ErrUnread is the file as it stands, or the home's own, not reading as its form.
var ErrUnread = errors.New("does not read")

// Back is the settings file without what is the run's: the home's own, with what
// changed in now since the launch, but for what is the run's.
//
// Home comes back byte for byte where nothing else changed, whether or not it
// reads. A file deleted since stays deleted. One that doesn't read any more, or a
// change beside a home that doesn't, is [ErrUnread], for the caller to give home
// back whole.
func Back(t Texts, run Run) (Result, error) {
	if !run.Form.Valid() {
		return Result{}, fmt.Errorf("homesettings: no form %q", run.Form)
	}
	if t.Now.equal(t.Launched) || t.Now.equal(t.Home) {
		return Result{Text: t.Home}, nil
	}
	if !t.Now.Exists {
		return Result{}, nil
	}
	n, err := run.Form.values(t.Now.Bytes)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrUnread, err)
	}
	l, err := run.Form.values(t.Launched.Bytes)
	if err != nil {
		return Result{}, fmt.Errorf("homesettings: the file as launched: %w", err)
	}
	if t.Launched.Exists && same(n, l) {
		return Result{Text: t.Home}, nil
	}
	h, err := run.Form.values(t.Home.Bytes)
	if err != nil {
		return Result{}, fmt.Errorf("the home's own %w: %w", ErrUnread, err)
	}
	f, err := run.Form.values(t.From.Bytes)
	if err != nil {
		return Result{}, fmt.Errorf("homesettings: the home's own as launched: %w", err)
	}
	want, dropped := run.merged(h, f, l, n)
	if same(want, h) {
		return Result{Text: t.Home, Dropped: dropped}, nil
	}
	home := t.Home
	if !home.Exists {
		if len(want) == 0 {
			return Result{Dropped: dropped}, nil
		}
		// SOMEBODY'S OWN COMMENTS are the only ones, where the home had no file.
		home = t.Now
	}
	edit := editJSON
	if run.Form == TOML {
		edit = editTOML
	}
	back, err := run.Form.written(home.Bytes, want, edit)
	back.Dropped = dropped
	return back, err
}

func (t Text) equal(o Text) bool { return t.Exists == o.Exists && bytes.Equal(t.Bytes, o.Bytes) }

// written is text changed by edit to hold exactly want, read back, or want encoded anew
// where edit finds no place for it or its text reads otherwise.
func (f Form) written(text []byte, want map[string]any, edit func([]byte, map[string]any) ([]byte, bool)) (Result, error) {
	encode := encodeTOML
	if f != TOML {
		encode = encodeJSON
	}
	if edited, ok := edit(text, want); ok {
		if got, err := f.values(edited); err == nil && same(got, want) {
			return Result{Text: Text{Bytes: edited, Exists: true}}, nil
		}
	}
	encoded, err := encode(want)
	if err != nil {
		return Result{}, fmt.Errorf("homesettings: encoding the settings: %w", err)
	}
	if got, err := f.values(encoded); err != nil || !same(got, want) {
		return Result{}, fmt.Errorf("homesettings: the settings do not read back as they were encoded (%w)", err)
	}
	return Result{Text: Text{Bytes: encoded, Exists: true}, CommentsLost: f.commented(text)}, nil
}

// values reads text, an empty one as holding nothing.
func (f Form) values(text []byte) (map[string]any, error) {
	if f != TOML {
		return jsonValues(text, f == JSONC)
	}
	return tomlValues(text)
}

// commented reports whether text holds a comment, or can't be told not to.
func (f Form) commented(text []byte) bool {
	if f != TOML {
		return jsonCommented(text)
	}
	return tomlCommented(text)
}
