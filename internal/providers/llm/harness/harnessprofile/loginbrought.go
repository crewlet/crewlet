package harnessprofile

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/envfile"
)

// Brought is what one copy of a mixed file brings the home it is put in, which goes
// out of it again with the login: NAMES AND DIGESTS, never a value, so a box's record
// of it holds nothing of the file's.
type Brought struct {
	// Keys is each login key a `.env` file sets. Each signs in to a service of its
	// own, so one a setup step set beside them is the agent's and stays. None for
	// another format: its harness writes its login there itself, so all of it goes.
	Keys []string `json:"keys,omitempty"`

	// Settings is the path to each value beside the login that is no object, sorted.
	Settings [][]string `json:"settings,omitempty"`

	// Addresses is the digest of each address a `.env` file names, by its variable,
	// one without its key too: that key may come in the environment.
	Addresses map[string]string `json:"addresses,omitempty"`
}

// Brings is what content, a copy of the file, brings a home it is put in whole.
func (r FileRule) Brings(content []byte) (Brought, error) {
	if !r.Mixed() {
		return Brought{}, nil
	}
	doc, err := r.decode(content)
	if err != nil {
		return Brought{}, fmt.Errorf("reading %s for what it brings: %w", r.Name, err)
	}
	var by Brought
	if r.dotenv() {
		by.Keys = slices.DeleteFunc(slices.Sorted(slices.Values(r.LoginKeys)), func(key string) bool {
			_, held := doc[key]
			return !held
		})
		by.Addresses = digestsOf(doc, r.names)
	}
	for _, path := range r.loginPaths() {
		dropKey(doc, path)
	}
	by.Settings = settingPaths(doc, nil)
	return by, nil
}

// SignsInAs reports whether home, a home's copy, is still the sign-in that shared,
// the shared copy, is, both read less what by, what the home was given, does not
// name: the same account ([FileRule.SameAccount]), each key at the address it came
// with. Another service's key beside them says nothing of it. A copy whose tokens are
// gone ([FileRule.TokenKeys]) is no sign-in, whatever account the file names or does
// not, and neither is one that does not read, of a mixed file or one with those.
func (r FileRule) SignsInAs(home, shared []byte, by Brought) bool {
	if !r.dotenv() {
		if r.Mixed() || len(r.TokenKeys) > 0 {
			h, err := r.decode(home)
			if err != nil {
				return false
			}
			if s, err := r.decode(shared); err == nil && len(r.signedOut(h, s)) > 0 {
				return false
			}
		}
		return r.SameAccount(home, shared)
	}
	now, err := r.Brings(shared)
	if err != nil || !slices.Equal(now.Keys, by.Keys) || !maps.Equal(now.Addresses, by.Addresses) {
		return false
	}
	named, err := r.addressesBeside(home, by)
	return err == nil && maps.Equal(named, by.Addresses) && r.SameAccountOf(home, shared, by)
}

// SameAccountOf is [FileRule.SameAccount] of the keys by names alone.
func (r FileRule) SameAccountOf(home, shared []byte, by Brought) bool {
	if !r.dotenv() {
		return r.SameAccount(home, shared)
	}
	held := r
	held.IdentityKeys = slices.DeleteFunc(slices.Clone(r.IdentityKeys), func(key string) bool {
		return slices.Contains(r.LoginKeys, key) && !slices.Contains(by.Keys, key)
	})
	return held.SameAccount(home, shared)
}

// addressesBeside is the digest of each address content names for a login that by
// is, by its variable: of its keys, and where by names one.
func (r FileRule) addressesBeside(content []byte, by Brought) (map[string]string, error) {
	doc, err := r.decode(content)
	if err != nil {
		return nil, fmt.Errorf("reading %s for its addresses: %w", r.Name, err)
	}
	keys := setOf(by.Keys)
	return digestsOf(doc, func(name string) bool {
		_, brought := by.Addresses[name]
		return brought || r.goesWith(name, keys, doc)
	}), nil
}

// Without takes a login out of content, a copy of the file, with what it came with:
// rest is what stays, in content's layout, and taken what went. by is what the login
// brought, nil where nobody wrote that down, when every login key goes. An address
// of a key that so goes, which the login did not bring, is commented out
// ([commentedOut]) and dropped names it, sorted; a key that stays keeps its own. rest
// is nil where nothing stays, as of any login file.
func (r FileRule) Without(content []byte, by *Brought) (rest, taken []byte, dropped []string, err error) {
	if !r.Mixed() {
		return nil, content, nil, nil
	}
	doc, err := r.decode(content)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("reading %s for its settings: %w", r.Name, err)
	}
	going := r.loginPaths()
	if by == nil {
		by = &Brought{}
	} else {
		if r.dotenv() {
			going = nil
			for _, key := range by.Keys {
				going = append(going, []string{key})
			}
		}
		going = append(going, by.Settings...)
	}
	out := map[string]any{}
	for _, path := range going {
		moveKey(out, doc, path)
	}
	r.dropAddresses(doc, out, out, r.leavesWith)
	if len(out) == 0 && len(doc) > 0 {
		return content, nil, nil, nil
	}
	if taken, err = r.encode(out, nil); err != nil {
		return nil, nil, nil, err
	}
	var notes []byte
	if r.dotenv() {
		notes, dropped = commentedOut(content, func(line envLine) string {
			if _, gone := out[line.name]; gone && r.names(line.name) && by.Addresses[line.name] != digestOf(line.value()) {
				return whyAddress
			}
			return ""
		})
	}
	if len(doc) == 0 {
		return notes, taken, dropped, nil
	}
	if rest, err = r.encode(doc, content); err != nil {
		return nil, nil, nil, err
	}
	return withNotes(rest, notes), taken, dropped, nil
}

// Onto is home, a home's copy of a mixed file, signed in by shared: all of shared,
// its settings with its login, over what home holds beside it. A login of home's
// own goes, but in a `.env` file, where another service's key stays with its
// address. An address there of a key shared brings is commented out where shared
// does not set it alike, since that key goes where shared says, or by default, and each
// other key the harness would send there with it ([FileRule.others]); dropped names
// those, sorted.
func (r FileRule) Onto(home, shared []byte) (out []byte, dropped []string, err error) {
	doc, err := r.decode(home)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the home's %s: %w", r.Name, err)
	}
	from, err := r.decode(shared)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the shared %s: %w", r.Name, err)
	}
	if !r.dotenv() {
		for _, path := range r.loginPaths() {
			dropKey(doc, path)
		}
		overlay(doc, from)
		out, err = r.encode(doc, home)
		return out, nil, err
	}
	was := maps.Clone(doc)
	r.dropAddresses(doc, from, nil, r.goesWith)
	others := r.others(slices.DeleteFunc(slices.Collect(maps.Keys(was)), func(name string) bool { return doc[name] != nil }), from, doc)
	for name := range others {
		delete(doc, name)
	}
	overlay(doc, from)
	notes, dropped := commentedOut(home, func(line envLine) string {
		_, sets := from[line.name]
		switch {
		case others[line.name] != "":
			return whyOther(others[line.name])
		case r.names(line.name) && doc[line.name] != was[line.name] && (!sets || line.value() != from[line.name]):
			return whyAddress
		}
		return ""
	})
	if out, err = r.encode(doc, home); err != nil {
		return nil, nil, err
	}
	return withNotes(out, notes), dropped, nil
}

// AddressesOf is each variable of a `.env` file that may say where key goes.
func (r FileRule) AddressesOf(key string) []string {
	if vendorOf(key) == "" {
		return r.Addresses[key]
	}
	return slices.Concat(r.Addresses[key], r.ByHost)
}

// KeyValues is what content, a copy of a `.env` file, sets each of keys to that it sets.
func (r FileRule) KeyValues(content []byte, keys []string) (map[string]string, error) {
	doc, err := r.decode(content)
	if err != nil {
		return nil, fmt.Errorf("reading %s for its keys: %w", r.Name, err)
	}
	values := map[string]string{}
	for _, key := range keys {
		if value := textOf(doc[key]); value != "" {
			values[key] = value
		}
	}
	return values, nil
}

// LessAddresses is content, a copy of a `.env` file, with each address there of a
// key of keys, which a launch hands its run beside the file, commented out
// ([commentedOut]), and their names sorted; content itself for none. One that own
// names is the launch's own and stays, as does one of a key the file holds: the two are one
// sign-in, and the file's. AS THE HARNESS READS IT ([readEnv]), never
// decoded: the file is not the engine's, so one [envfile.ReadFile] refuses loses the
// address too, and every other line stays as it is. Each other key the harness would take in
// turn with one of keys goes with that address ([FileRule.others]).
func (r FileRule) LessAddresses(content []byte, keys, own []string) (rest []byte, names []string, err error) {
	if len(r.Addresses) == 0 {
		return content, nil, nil
	}
	if err = Fits(content); err != nil && r.Pool != nil {
		return nil, nil, err
	}
	read, err := readEnv(content)
	if err == nil && r.Pool != nil {
		err = asWritten(read.lines)
	}
	if err != nil {
		return nil, nil, err
	}
	if read = read.resolve(noEnv, true, noneGone); read.past != nil {
		return nil, nil, read.past
	}
	// A bare name takes back no value above it: that line goes too ([AddressNames.findUnalike]).
	ends, held := read.ends(func(set envSet) bool { return set.bare }), map[string]any{}
	for name, end := range ends {
		holds := least(end.values, func(value string) Holding { return holdingIn(value, func(string) Holding { return HoldsNothing }) })
		if end.sure && (holds == HoldsKey || holds == HoldsText && (r.Pool == nil || len(r.Addresses[name]) == 0)) {
			held[name] = end.values[0]
		}
	}
	brought := setOf(slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return held[key] != nil }))
	goes := map[string]bool{} // Each address there, once.
	for name, end := range ends {
		if slices.Contains(own, name) || !r.names(name) && !standsIn(r.ByHost, name) {
			continue
		}
		was, holds := held[name]
		goes[name] = slices.ContainsFunc(end.values, func(value string) bool {
			held[name] = value
			return r.goesWith(name, brought, held)
		})
		if delete(held, name); holds {
			held[name] = was
		}
	}
	beside := map[string]any{}
	for name, end := range ends {
		if i := slices.IndexFunc(end.values, maySign); i >= 0 && !slices.Contains(own, name) {
			beside[name] = end.values[i]
		}
	}
	others := r.others(slices.DeleteFunc(slices.Collect(maps.Keys(goes)), func(name string) bool { return !goes[name] }), brought, beside)
	rest, taken := read.less(content, nil, func(set envSet) string {
		switch {
		case set.bare:
		case goes[set.name]:
			return whyAddress
		case others[set.name] != "":
			return whyOther(others[set.name])
		}
		return ""
	})
	return rest, taken.Settings(), nil
}

// linesOf is content, a copy of a `.env` file, by its lines. ONE IN ANOTHER ENCODING IS
// REFUSED, since a harness may put it right before it reads it and no name here is found.
func linesOf(content []byte) ([]envLine, error) {
	if bytes.IndexByte(content, 0) >= 0 {
		return nil, errors.New("it holds a NUL byte, as one that is no UTF-8 does: write it as UTF-8")
	}
	return envLines(content), nil
}

// less is content with each line commented out of an assignment that why
// gives a reason for, saying none twice, and taken each variable; content for none. OF ONE
// ALONE its line goes, and the value around it keeps the comment. One that known, where it is
// given, says no to is said by its line.
func (f readings) less(content []byte, known func(name string) bool, why func(envSet) string) (rest []byte, taken AllTakenOut) {
	goes, whys := map[int]int{}, map[int]string{} // To the line after the last of each, by its first.
	for _, set := range f.sets {
		if says := why(set); says != "" {
			goes[set.from] = max(goes[set.from], set.to)
			whys[set.from] = cmp.Or(whys[set.from], says)
			name := set.name
			if known != nil && !known(name) {
				name = fmt.Sprintf("line %d", set.from+1) // It may be a key, as [AddressRule.placing] has it.
			}
			taken = append(taken, TakenOut{Setting: name, Why: says})
		}
	}
	if taken == nil {
		return content, nil
	}
	was, marks := plainEnds(content), map[string][]int{} // Where each line is that a launch commented out.
	for at := 0; at < len(was); {
		line, _, _ := strings.Cut(was[at:], "\n")
		if strings.HasPrefix(line, commentMark) {
			marks[line] = append(marks[line], at)
		}
		at += len(line) + 1
	}
	now := map[string]bool{}
	said := func(notes string) bool {
		first, _, _ := strings.Cut(notes, "\n")
		before := now[notes] || slices.ContainsFunc(marks[first], func(at int) bool { return strings.HasPrefix(was[at:], notes) })
		now[notes] = true
		return before
	}
	for i := 0; i < len(f.lines); {
		to := goes[i]
		if to == 0 {
			rest = append(rest, f.lines[i].text...)
			i++
			continue
		}
		var notes []byte
		for says := ""; i < to; i++ {
			says = cmp.Or(whys[i], says)
			if to = max(to, goes[i]); len(bytes.TrimSpace(f.lines[i].text)) > 0 {
				notes = append(notes, f.lines[i].note(says)...)
			}
			notes = append(notes, f.lines[i].ending()...)
		}
		if !said(plainEnds(notes)) {
			rest = append(rest, notes...)
		}
	}
	return rest, taken.sorted()
}

// plainEnds is text with "\n" at the end of each line, the last one too.
func plainEnds(text []byte) string {
	plain := strings.ReplaceAll(strings.ReplaceAll(string(text), "\r\n", "\n"), "\r", "\n")
	return strings.TrimSuffix(plain, "\n") + "\n"
}

// names reports whether name is an address or endpoint of any key's.
func (r FileRule) names(name string) bool {
	for _, declared := range r.Addresses {
		if standsIn(declared, name) {
			return true
		}
	}
	return false
}

// goesWith reports whether name is an address of a key that keys holds, and no other
// key's, which doc holds beside it: AN ADDRESS BELONGS TO THE KEY BESIDE IT that
// signs its route in, before one that only may ([FileRule.MaySign]). One whose host may
// name the key is the key's too, by its value in doc ([FileRule.ByHost]). WHERE THE HARNESS
// TAKES A ROUTE'S KEYS IN TURN ([FileRule.Pool]) no other keeps it from the one in keys, and
// each such goes with it ([FileRule.others]).
func (r FileRule) goesWith(name string, keys, doc map[string]any) bool {
	return r.signer(name, keys) != "" || r.leavesWith(name, keys, doc)
}

// signer is the key of keys by which the calls to the address name are signed in, "" for none.
func (r FileRule) signer(name string, keys map[string]any) string {
	var signing []string
	for key, value := range keys {
		if heldValue(value) && r.pools(name, key) {
			signing = append(signing, key)
		}
	}
	if len(signing) == 0 {
		return ""
	}
	return slices.Min(signing)
}

// pools reports whether key is one the harness may sign calls to the address name by, a numbered
// one too ([SignInRoute.isSignedBy]).
func (r FileRule) pools(name, key string) bool {
	return slices.Contains(r.Pool[name], key) || slices.Contains(r.Pool[name], unnumbered(key))
}

// others is each key that doc holds beside those of keys where one of addresses, which go
// with a key of keys, says where both are sent: with that one. A KEY GOES WITH ITS ADDRESS, or
// it would be sent to another.
func (r FileRule) others(addresses []string, keys, doc map[string]any) map[string]string {
	others := map[string]string{}
	for _, address := range addresses {
		signer := r.signer(address, keys)
		if signer == "" {
			continue
		}
		for name, value := range doc {
			if text := fmt.Sprint(value); !heldValue(keys[name]) && r.pools(address, name) && maySign(text) &&
				!slices.ContainsFunc(refsIn(text), func(ref string) bool { return heldValue(keys[ref]) }) {
				others[name] = signer
			}
		}
	}
	return others
}

// leavesWith is [FileRule.goesWith] for keys that sign nothing in any more: whichever other
// of its route doc holds keeps the address, since that one signs it in now.
func (r FileRule) leavesWith(name string, keys, doc map[string]any) bool {
	goes := false
	for key, declared := range r.Addresses {
		if !standsIn(declared, name) {
			continue
		}
		goes = goes || heldValue(keys[key])
		if !standsIn(r.MaySign[key], name) && r.holdsOther(doc, key, keys) {
			return false
		}
	}
	if goes || !heldValue(doc[name]) || !standsIn(r.ByHost, name) {
		return goes
	}
	var held []string
	for key, value := range keys {
		if heldValue(value) {
			held = append(held, key)
		}
	}
	return len(keysAt(fmt.Sprint(doc[name]), held)) > 0
}

// holdsOther reports whether doc sets key, or a numbered one, to what the harness takes for a
// key, and keys doesn't hold that one: anything, by key alone, for a harness whose reading
// isn't known ([FileRule.Pool]).
func (r FileRule) holdsOther(doc map[string]any, key string, keys map[string]any) bool {
	if r.Pool == nil {
		return heldValue(doc[key]) && !heldValue(keys[key])
	}
	for name, value := range doc {
		if (name == key || unnumbered(name) == key) && heldValue(value) && !heldValue(keys[name]) &&
			holdingIn(fmt.Sprint(value), func(name string) Holding { return HoldingOf(textOf(doc[name])) }) == HoldsKey {
			return true
		}
	}
	return false
}

// dropAddresses moves each address in doc that goes with a key that keys holds into out, nil
// to keep none.
func (r FileRule) dropAddresses(doc, keys, out map[string]any, goes func(name string, keys, doc map[string]any) bool) {
	// THE KEYS AS THEY ARE NOW: out may be keys, and gains the addresses.
	keys = maps.Clone(keys)
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		if goes(name, keys, doc) {
			moveKey(out, doc, []string{name})
		}
	}
}

func standsIn(declared []string, name string) bool {
	return slices.ContainsFunc(declared, func(d string) bool { return stands(d, name) })
}

// setOf is names as the keys of a document that holds each.
func setOf(names []string) map[string]any {
	set := map[string]any{}
	for _, name := range names {
		set[name] = name
	}
	return set
}

// digestsOf is the digest of each value of doc whose name take picks, nil for none.
func digestsOf(doc map[string]any, take func(name string) bool) map[string]string {
	var out map[string]string
	for name, value := range doc {
		if !heldValue(value) || !take(name) {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = digestOf(value)
	}
	return out
}

func digestOf(value any) string {
	sum := sha256.Sum256([]byte(fmt.Sprint(value)))
	return hex.EncodeToString(sum[:])
}

// commentedOut is each line of content that commentMark opens, then each that out
// says why of, commented out, every one once; and the names of those, sorted.
func commentedOut(content []byte, out func(envLine) string) (notes []byte, names []string) {
	var kept, made []string
	for _, line := range envLines(content) {
		if text := string(bytes.TrimRight(line.text, "\r\n")); strings.HasPrefix(text, commentMark) {
			kept = append(kept, text)
		} else if line.name == "" {
			continue
		} else if why := out(line); why != "" {
			made, names = append(made, line.note(why)), append(names, line.name)
		}
	}
	said := map[string]bool{}
	for _, note := range append(kept, made...) {
		if !said[note] {
			said[note] = true
			notes = append(append(notes, note...), '\n')
		}
	}
	slices.Sort(names)
	return notes, slices.Compact(names)
}

// withNotes is content, a `.env` file's variables, with notes below them.
func withNotes(content, notes []byte) []byte {
	if len(notes) == 0 {
		return content
	}
	if len(content) > 0 && content[len(content)-1] != '\n' {
		content = append(content, '\n')
	}
	return append(content, notes...)
}

// envLine is one line of a `.env` file with its ending, and the variable it assigns by
// itself, "" for none.
type envLine struct {
	text []byte
	name string
}

// note is the line commented out for why, without its ending.
func (l envLine) note(why string) string {
	return markOf(why) + strings.TrimSpace(strings.TrimPrefix(string(l.text), "\ufeff"))
}

// value is what the line assigns, "" where the engine's reader refuses it.
func (l envLine) value() any {
	vars, err := envfile.ReadFile(bytes.TrimPrefix(l.text, []byte("\ufeff")))
	if err != nil {
		return ""
	}
	return vars[l.name]
}

// valueText is value as text.
func (l envLine) valueText() string {
	text, _ := l.value().(string)
	return text
}

func (l envLine) ending() []byte { return l.text[len(bytes.TrimRight(l.text, "\r\n")):] }

// envAssignment is a line of a `.env` file that assigns a variable, as a dotenv
// reader takes it: exported or not, its name quoted or not. BUILT AT FIRST USE:
// every start of the binary, a hook's included, pays for what a package builds.
var envAssignment = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:\x{FEFF})?\s*(?:export\s+)?'?([^\s='#]+)'?\s*=`)
})

// envLines is content line by line, each ended by "\n", "\r" or both.
func envLines(content []byte) []envLine {
	var lines []envLine
	for len(content) > 0 {
		end := len(content)
		if at := bytes.IndexAny(content, "\r\n"); at >= 0 {
			end = at + 1
			if content[at] == '\r' && end < len(content) && content[end] == '\n' {
				end++
			}
		}
		line := envLine{text: content[:end]}
		if m := envAssignment().FindSubmatch(bytes.TrimRight(line.text, "\r\n")); m != nil {
			line.name = string(m[1])
		}
		lines, content = append(lines, line), content[end:]
	}
	return lines
}
