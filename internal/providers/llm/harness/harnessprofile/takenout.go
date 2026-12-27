package harnessprofile

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// TakenOut is a setting a launch commented out of a harness's file, by its place there
// ([AddressRule.placing]), and why, with what a person does about it: ITS LINE STAYS COMMENTED OUT once that is done, so each says its own.
type TakenOut struct{ Setting, Why string }

func (t TakenOut) String() string { return t.Setting + ": " + t.Why }

// AllTakenOut is each such setting of a file.
type AllTakenOut []TakenOut

// Settings is the place of each, once.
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

// sorted is a by the settings' places, each said once.
func (a AllTakenOut) sorted() AllTakenOut {
	slices.SortFunc(a, func(x, y TakenOut) int { return cmp.Or(cmp.Compare(x.Setting, y.Setting), cmp.Compare(x.Why, y.Why)) })
	return slices.Compact(a)
}

// Why a setting is commented out. NONE HOLDS A QUOTE, A BACKSLASH OR A $, since the mark may
// stand in a quoted value of several lines, which it must not end or change the reading of;
// AND NONE A WORD OF THE FILE'S, which may be a key in a name's place: a log says each too. A mark in a YAML file
// holds such words beside its reason, by [filePlaces].
const (
	whyAddress = "the address of this sign-in is set in its entry, not here: set it there"
	whyKey     = "a key of the entry stays only beside its own address: name one of your own here"
	whyBeside  = "it goes together with its address, which this run leaves out: write both in an endpoint of your own, or set both at an entry of your own"
	whyEmpty   = "nothing is left in it: set something there"
	whyLent    = "a key of the entry is for its own provider: set one of your own here"
	whyOpen    = "the launch names the provider: name one here"
	whyUnsaid  = "the harness could not say which provider this name is: name the provider by its id"
	whyUnalike = "releases of the harness read this line differently: write its name and value as one plain line"
	whyUnread  = "the harness reads no key by this setting here: write it as api_key"
	whyUnsure  = "the harness may read no key by this setting here: write it as api_key"
	whyAll     = "settings here lead from one to another in more steps than a launch follows: write what you need of them with no reference"
	whyUnset   = "nothing sets the variable it names: set it" + setIt
	whyNoKey   = "the launch sees no key of the endpoint it names: write one there, or set the variable it names" + setIt

	whyNoneHere  = "the harness takes this value for no key: write a real one here"
	whyNoneThere = "the harness takes what the variable it names holds for no key: set a real one" + setIt

	setIt = " in .env or role.sandbox.env"
)

// whyEntry is why an entry goes whole for settings, the places of all it holds ([whyBeside]), and
// under, where the part it stood in stays, that its lines go back there.
func whyEntry(settings []string, under string) string {
	why := whyEmpty
	if len(settings) > 0 {
		why = "of " + strings.Join(settings, ", ") + ": " + whyBeside
	}
	if under != "" {
		why += "; these lines belong under " + under
	}
	return why
}

// whyOther is why a person's own key goes for a provider the launch's in signer signs in to
// ([AddressNames.others]).
func whyOther(signer string) string {
	return "the entry signs in to this provider, and the harness may use any key it finds for it: to sign in by another, set " + signer + " to it" + setIt
}

// whyNone is why a setting goes whose key, by a variable or written out, holds what the
// harness takes for none.
func whyNone(byVariable bool, held Holding) string {
	switch {
	case !byVariable:
		return whyNoneHere
	case held < HoldsText:
		return whyUnset
	}
	return whyNoneThere
}

// commentMark opens a line Crewlet commented out. NEVER DELETED: the file may be a person's
// own, kept behind a link, and the setting theirs to restore.
const commentMark = "# Commented out by Crewlet ("

// markOf is what stands before a setting commented out for why.
func markOf(why string) string { return commentMark + why + markEnd }

const markEnd = " and take this mark away): "

// markOfEmptied is [markOf] above a setting that is left empty below it ([settingsEmptied]): a file
// with two lines of one name is refused, by Hermes as a whole (measured on 0.23.3 and 1.1.1).
func markOfEmptied(why string) string {
	return commentMark + why + " and take this mark and the empty line below it away): "
}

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
