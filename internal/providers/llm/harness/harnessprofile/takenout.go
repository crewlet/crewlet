package harnessprofile

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/redact"
)

// TakenOut is a setting a launch commented out of a harness's file, and why, with what a
// person does about it: ITS LINE STAYS COMMENTED OUT once that is done, so each says its own.
type TakenOut struct{ Setting, Why string }

func (t TakenOut) String() string { return t.Setting + ": " + t.Why }

// AllTakenOut is each such setting of a file, by its name.
type AllTakenOut []TakenOut

// Settings is the name of each, once.
func (a AllTakenOut) Settings() []string {
	var names []string
	for _, one := range a {
		names = append(names, one.Setting)
	}
	return slices.Compact(names)
}

// someOf is names for an error a person reads: the first of them, and how many more.
func someOf(names []string) string {
	const most = 10
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
}

// sorted is a by the settings' names, each said once.
func (a AllTakenOut) sorted() AllTakenOut {
	slices.SortFunc(a, func(x, y TakenOut) int { return cmp.Or(cmp.Compare(x.Setting, y.Setting), cmp.Compare(x.Why, y.Why)) })
	return slices.Compact(a)
}

// Why a setting is commented out. NONE HOLDS A QUOTE, A BACKSLASH OR A $, since the mark may
// stand in a quoted value of several lines, which it must not end or change the reading of.
const (
	whyAddress = "a run signs in at the address of its entry: set it there"
	whyKey     = "a key of the entry stays only beside its own address: name one of your own here"
	whyLent    = "a key of the entry is for its own provider: set one of your own here"
	whyOpen    = "the launch names the provider: name one here"
	whyUnalike = "releases of the harness read this line differently: write its name and value as one plain line"
	whyUnread  = "the harness reads no key by this setting here: write it as api_key"
	whyAll     = "settings here lead from one to another in more steps than a launch follows: write what you need of them with no reference"
	setIt      = " in .env or role.sandbox.env"
)

// whyOther is why a person's own key goes that signs in to a provider the launch's key in
// signer does ([AddressNames.others]).
func whyOther(signer string) string {
	return "the keys of a provider all go to one address, and the entry signs in to this one: to sign in by another, set " + signer + " to it" + setIt
}

// whyUnset is why a setting goes that names a key by variable, which has no value.
func whyUnset(variable string) string {
	if !sayable(variable) {
		return "nothing sets the variable it names: set it" + setIt
	}
	return "nothing sets " + variable + ": set it" + setIt
}

// whyNone is why a setting goes whose key, by variable or, for "", written out, holds what
// the harness takes for none.
func whyNone(variable string, held Holding) string {
	switch {
	case held < HoldsText && variable != "":
		return whyUnset(variable)
	case sayable(variable):
		return "the harness takes what " + variable + " holds for no key: set a real one" + setIt
	}
	return "the harness takes this value for no key: write a real one here"
}

// whyNoKey is why a reference to an endpoint goes that has no key of its own the launch
// sees, or names one by variable, "" for none. A shell profile may set that one.
func whyNoKey(variable string) string {
	if !sayable(variable) {
		return "the launch sees no key of the endpoint it names: give it one"
	}
	return "the launch sees no key of the endpoint it names: set " + variable + setIt
}

// sayable reports whether variable may be said in a log: written as variables are, since a
// person may have put the key itself where its variable's name goes.
func sayable(variable string) bool {
	return plainVariable().MatchString(variable) && !redact.Contains(variable)
}

var plainVariable = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`) })

// commentMark opens a line Crewlet commented out. NEVER DELETED: the file may be a person's
// own, kept behind a link, and the setting theirs to restore.
const commentMark = "# Commented out by Crewlet ("

// markOf is what stands before a setting commented out for why.
func markOf(why string) string { return commentMark + why + markEnd }

const markEnd = " and take this mark away): "

// takenOutOf is each variable that a line of lines sets which a launch commented out.
func takenOutOf(lines []envLine) []string {
	var names []string
	for _, line := range lines {
		if text := string(line.text); strings.HasPrefix(text, commentMark) {
			_, was, _ := strings.Cut(text, markEnd)
			for _, one := range envLines([]byte(was)) {
				if one.name != "" {
					names = append(names, one.name)
				}
			}
		}
	}
	return names
}
