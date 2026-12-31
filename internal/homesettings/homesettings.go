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
// WHICH LAUNCH a text was made from the text itself tells, not the place it lies at: several runs
// write one file, an editor open since before a launch saves an earlier one's text, and a file is moved
// over a link to it. Nothing that leads into ANY of the runs stays ([Texts.Launches]).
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
	"slices"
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
	// read is every launch's text as it was read before ([Run.once]), nil to read each time.
	read map[string]map[string]any
}

// Texts are the texts [Back] decides by. From is the home's own as the launch
// that wrote Launched had it: what else Launched holds is that run's. Home is the
// home's own as it is held now, which holds what an earlier look found changed.
//
// Launches is every launch there was, that one among them, the oldest first: what stands in Now
// may be an earlier one's, or was read before the last ([Run.wrote]).
//
// Seen says that Launched is no launch's but Now as an earlier look took it up, which Now is held to, unless it was made
// from another launch's text since. Over says that Now was saved over a link to the settings file: made from that file, it
// lacks what somebody took out; made anew, what it never had. THE ADDRESS OF THE RUN TELLS THE FIRST ([Run.addressed]), an
// entry of the home's own as it was ([Run.keeps]) either ([Change.Left]). With neither, nothing goes.
type Texts struct {
	Home, From, Launched, Now Text
	Launches                  []Launch
	Seen, Over                bool
	// Beside is the file as it stood when Now, saved over a link to it, was taken up and the link made again: WHAT BOTH
	// SAID THEN IS THE FILE'S TO SAY SINCE, so an entry taken out of it later does not come back by Now.
	Beside Text
	// Since is what the file was changed in after Now was saved over a link to it: THE LATER SAVE COUNTS, so each such entry
	// is as Home has it, whatever Now has there.
	Since []Told
}

// Result is what [Back] answers: the file as it is to stand, whether the
// comments of the text it was made from are lost, whether one written since is
// (RemarksLost: only values are taken up), and the entries somebody changed
// whose change is not kept, by path. What two texts changed is the later one's, which the
// caller finds by [Run.Missing].
type Result struct {
	Text
	CommentsLost bool
	RemarksLost  bool
	Dropped      []string
}

// What a text says nothing by, for the caller to give home back whole.
var (
	// ErrUnread is the file as it stands, or the home's own, not reading as its form.
	ErrUnread = errors.New("does not read")
	// ErrEmpty is a file left with nothing in it but white space, where the home's own
	// has more: a save opens the file so, and one cut short there leaves it so. Somebody who
	// wants no settings leaves `{}`, a comment or no file.
	ErrEmpty = errors.New("was left empty")
	// ErrCut is a file that is a beginning of what the launch wrote: it may still read, `300`
	// as `30`, or without its last tables. Somebody who took those out finds it kept, and named.
	ErrCut = errors.New("was cut short")
)

// Back is the settings file without what is the run's: the home's own, with what
// changed in now since the launch, but for what is the run's.
//
// Home comes back byte for byte where nothing else changed, whether or not it
// reads. A file deleted since stays deleted. One that doesn't read any more, or a
// change beside a home that doesn't, is [ErrUnread], and one a save left unfinished
// [ErrEmpty] or [ErrCut].
func Back(t Texts, run Run) (Result, error) {
	c, err := run.Changed(t)
	if err != nil {
		return Result{}, err
	}
	return run.Apply(t.Home, c)
}

// Change is what one text says of the home's own: nothing (want nil), that the file is
// deleted, or what it is to hold, with the entries whose change is not kept.
type Change struct {
	deleted bool
	want    map[string]any
	now     Text
	dropped []string
	remarks []string // the comments written since
	// Spared is each entry, by path, that the text lacks and the home keeps, since nothing shows that it was
	// taken out ([Texts].Over).
	Spared []string
	// Replaced is each server of the home's own, by path, that such a text has another by the name of: SOMEBODY WROTE
	// THE ONE THAT GOES, and nothing shows that who saved the text knew of it.
	Replaced []string
	// Left is the change with nothing taken out, where the text takes something out and may have been made anew: the
	// caller keeps the file as it was, or goes by this.
	Left *Change
}

// Changed is what t.Now says of t.Home.
func (r Run) Changed(t Texts) (Change, error) {
	if !r.Form.Valid() {
		return Change{}, fmt.Errorf("homesettings: no form %q", r.Form)
	}
	switch {
	case t.Now.equal(t.Launched), t.Now.equal(t.Home):
		return Change{}, nil
	case !t.Now.Exists:
		return Change{deleted: true}, nil
	case t.Now.blank() && t.Home.Exists && !t.Home.blank():
		return Change{}, ErrEmpty
	}
	all, lerr := r.launches(t)
	if lerr != nil {
		return Change{}, lerr
	}
	n, err := r.Form.values(t.Now.Bytes)
	if made := r.wrote(all, t.Now, n, err == nil); !t.Seen || !r.wrote(all, t.Launched, all[0].l, true)[0].same(made[0].Launch) {
		all = made
	}
	t.From, t.Launched = all[0].From, all[0].Launched
	cut := !t.Now.blank() && bytes.HasPrefix(t.Launched.Bytes, t.Now.Bytes)
	if err != nil && !cut {
		return Change{}, fmt.Errorf("%w: %w", ErrUnread, err)
	}
	if err != nil {
		return Change{}, ErrCut
	}
	var remarks []string
	for _, c := range r.Form.comments(t.Now.Bytes) {
		if !bytes.Contains(t.Launched.Bytes, []byte(c)) {
			remarks = append(remarks, c)
		}
	}
	switch {
	case t.Launched.Exists && same(n, all[0].l): // its last line end alone may be gone
		return Change{remarks: remarks}, nil
	case cut:
		return Change{}, ErrCut
	}
	h, err := r.Form.values(t.Home.Bytes)
	if err != nil {
		return Change{}, fmt.Errorf("the home's own %w: %w", ErrUnread, err)
	}
	says := func(adds bool) Change {
		m := r.merged(h, all, n, adds)
		if b, berr := r.Form.values(t.Beside.Bytes); t.Beside.Exists && berr == nil {
			file := r.merged(h, r.wrote(all, t.Beside, b, true), b, false)
			m.want, _ = r.beyond(nil, entry{h, true}, entry{file.want, true}, entry{m.want, true}).value.(map[string]any)
		}
		if len(t.Since) > 0 {
			m.want, _ = r.since(nil, entry{h, true}, entry{m.want, true}, t.Since).value.(map[string]any)
			since := func(name string) bool {
				return slices.ContainsFunc(t.Since, func(s Told) bool { return s.Path == name })
			}
			m.spared, m.replaced = slices.DeleteFunc(m.spared, since), slices.DeleteFunc(m.replaced, since)
		}
		if same(m.want, h) {
			m.want = nil
		}
		return Change{want: m.want, now: t.Now, dropped: m.dropped, remarks: remarks, Spared: m.spared, Replaced: m.replaced}
	}
	change := says(false)
	if t.Over && !r.addressed(all[0], n) {
		left, knew := says(true), r.keeps(all, nil, entry{all[0].f, true}, entry{all[0].l, true}, entry{n, true})
		switch {
		case !knew && len(left.Spared)+len(left.Replaced) > 0:
			change = left
		case knew && len(left.Spared) > 0:
			change.Left = &left
		}
	}
	return change, nil
}

// Reads reports whether t reads as settings.
func (r Run) Reads(t Text) bool { _, err := r.Form.values(t.Bytes); return err == nil }

// Unfinished is how t reads as a save cut short of a file that read whole before: [ErrUnread], [ErrEmpty], or, of a beginning of it
// that breaks off inside an entry, a server being one, [ErrCut]. Nil where it does not: one that lacks whole entries alone may be
// somebody's removal, so it counts as it is ([Run.Gone]).
func (r Run) Unfinished(t, whole Text) error {
	w, err := r.Form.values(whole.Bytes)
	switch {
	case err != nil, !t.Exists, !whole.Exists, t.equal(whole):
		return nil //nolint:nilerr // what did not read before tells nothing of a cut
	case t.blank() && !whole.blank():
		return ErrEmpty
	}
	n, err := r.Form.values(t.Bytes)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrUnread, err)
	case bytes.HasPrefix(whole.Bytes, t.Bytes) && !r.partOf(nil, entry{n, true}, entry{w, true}):
		return ErrCut
	}
	return nil
}

// Gone is each entry, by path, that whole had, and t, the same file since, lacks, as back, what it is to have, does, where save still has it.
func (r Run) Gone(whole, t, back, save Text) (paths []string) {
	b, berr := r.Form.values(back.Bytes)
	s, serr := r.Form.values(save.Bytes)
	if errors.Join(berr, serr) != nil {
		return nil
	}
	for _, one := range r.Tells(Texts{Home: whole, From: whole, Launched: whole, Now: t}) {
		if one.Out && !r.entryAt(b, one.path).set && r.entryAt(s, one.path).set {
			paths = append(paths, one.Path)
		}
	}
	return paths
}

// Short is each entry, by path, that whole had, and neither cut, the same file found cut short, nor back, what it is to have, has so. One
// that cut lacks and back has with another value is nobody's loss: it was changed in a text that had it whole.
func (r Run) Short(whole, cut, back Text) (paths []string) {
	w, werr := r.Form.values(whole.Bytes)
	b, berr := r.Form.values(back.Bytes)
	if errors.Join(werr, berr) != nil {
		return nil
	}
	for _, one := range r.Tells(Texts{Home: whole, From: whole, Launched: whole, Now: cut}) {
		if had, has := r.entryAt(w, one.path), r.entryAt(b, one.path); had.set && !has.equal(had) && (!one.Out || !has.set) {
			paths = append(paths, one.Path)
		}
	}
	return paths
}

// partOf reports that each entry below path that n has is as whole has it.
func (r Run) partOf(path []string, n, whole entry) bool {
	nt, nok := n.table()
	wt, wok := whole.table()
	if n.equal(whole) || !nok || !wok || r.server(path) {
		return n.equal(whole)
	}
	for key := range nt {
		if !r.partOf(append(slices.Clone(path), key), at(nt, key), at(wt, key)) {
			return false
		}
	}
	return true
}

// Upon is changes with c, which [Run.Changed] told of a text whose Home was made, what [Run.Apply] made of home by them: SAVED
// AFTER THEM, a text that lacks what one of them added took it out, where beside them it would say nothing of that.
func (r Run) Upon(changes []Change, made Result, c Change) []Change {
	m, err := r.Form.values(made.Bytes)
	if err != nil {
		return append(changes, c)
	}
	if c.want == nil {
		c.want, c.now = m, made.Text
	}
	before := slices.Clone(changes)
	for i := range before {
		before[i].want = nil
	}
	return append(before, c)
}

// Stood is each entry, by path, that file, what the settings file itself tells, changed in home, that back still has so, and
// that t.Now, a text saved over a link to the file, has not: SOMEBODY MAY HAVE SET IT BACK THERE, which looks the same as a
// save from an older text, so it stays, and the caller says so. Of a text taken up before, only what the file had by then (t.Beside).
func (r Run) Stood(home Text, file Change, back Result, t Texts) []string {
	h, herr := r.Form.values(home.Bytes)
	b, berr := r.Form.values(back.Bytes)
	n, nerr := r.Form.values(t.Now.Bytes)
	if errors.Join(herr, berr, nerr) != nil || file.want == nil {
		return nil
	}
	had := []entry{{b, true}}
	if beside, err := r.Form.values(t.Beside.Bytes); t.Beside.Exists && err == nil {
		had = append(had, entry{beside, true})
	}
	return r.stood(nil, entry{h, true}, entry{file.want, true}, entry{n, true}, had...)
}

// Apply is home with changes, each of which [Run.Changed] told of that same home: an entry
// one of them changed is as that one has it, and one that two changed as the later has it. A DELETION COUNTS ONLY WHERE EVERY TEXT IS GONE: one that stands and says
// nothing new still says that the settings are there.
func (r Run) Apply(home Text, changes ...Change) (Result, error) {
	return r.ApplyIn(home, home, changes...)
}

// ApplyIn is [Run.Apply], written into the text in, which has its own changes of home among them: its comments stay.
func (r Run) ApplyIn(in, home Text, changes ...Change) (Result, error) {
	back, err := r.apply(in, home, changes)
	for _, c := range changes {
		back.RemarksLost = back.RemarksLost || slices.ContainsFunc(c.remarks, func(c string) bool { return !bytes.Contains(back.Bytes, []byte(c)) })
	}
	return back, err
}

func (r Run) apply(in, home Text, changes []Change) (Result, error) {
	var back Result
	var want map[string]any
	deleted := len(changes) > 0
	h, err := r.Form.values(home.Bytes)
	for _, c := range changes {
		back.Dropped = append(back.Dropped, c.dropped...)
		deleted = deleted && c.deleted
		switch {
		case c.want == nil:
			continue
		case err != nil:
			return Result{}, fmt.Errorf("the home's own %w: %w", ErrUnread, err)
		case want == nil:
			want = c.want
		default:
			want, _ = r.both(nil, entry{h, true}, entry{want, true}, entry{c.want, true}).value.(map[string]any)
		}
		if !home.Exists {
			// SOMEBODY'S OWN COMMENTS are the only ones, where the home had no file.
			back.Text = c.now
		}
	}
	switch {
	case want == nil && deleted:
		return back, nil
	case want == nil || same(want, h):
		if back.Text = home; in.equal(home) || err != nil {
			//nolint:nilerr // Nothing is to go into the home's own, so one that doesn't read is given back as it is.
			return back, nil
		}
		want, back.Text = h, in
	case home.Exists:
		back.Text = in
	case len(want) == 0:
		back.Text = Text{}
		return back, nil
	}
	edit := editJSON
	if r.Form == TOML {
		edit = editTOML
	}
	written, err := r.Form.written(back.Bytes, want, edit)
	back.Text, back.CommentsLost = written.Text, written.CommentsLost
	return back, err
}

// blank reports a text of nothing but white space, or none.
func (t Text) blank() bool { return len(bytes.TrimSpace(t.Bytes)) == 0 }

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
	return Result{Text: Text{Bytes: encoded, Exists: true}, CommentsLost: len(f.comments(text)) > 0}, nil
}

// values reads text, an empty one as holding nothing.
func (f Form) values(text []byte) (map[string]any, error) {
	if f != TOML {
		return jsonValues(text, f == JSONC)
	}
	return tomlValues(text)
}

// comments is the comments text holds, in their order, one a scan can't place among them.
func (f Form) comments(text []byte) []string {
	if f != TOML {
		return jsonComments(text)
	}
	return tomlComments(text)
}
