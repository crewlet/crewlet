package harnessprofile

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Holding is what a variable or a setting holds, AS THE HARNESS TAKES IT. In order: a value
// that may be one of several is held to the least of them ([least]).
type Holding int

const (
	// HoldsNothing is a variable nothing sets, or one whose value isn't known.
	HoldsNothing Holding = iota
	// HoldsBlank is one set to no value.
	HoldsBlank
	// HoldsText is a value the harness takes for no key of a provider's: a placeholder, or
	// one too short. It sends it to an endpoint of a person's own as it is.
	HoldsText
	// HoldsKey is a value it signs a provider's calls with.
	HoldsKey
)

// NoKeys is each value, in small letters, that Hermes takes for a placeholder and passes over
// for the provider's next key: ONE LIST IN 0.23.3, 1.0.8 AND 1.1.0 (read in
// hermes_cli/auth.py). The daily check asks the newest release for its own.
var NoKeys = []string{"*", "**", "***", "changeme", "your_api_key", "your_api_key_here", "your-api-key", "placeholder",
	"example", "dummy", "null", "none"}

// noKeyShape finds the other placeholders: your_…_here, and nothing but x, alone or after a
// key's usual beginning.
var noKeyShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:your_(?:.*_)?here|(?:sk-|ghp_|hf_)x+|[x _-]*x[x _-]*)$`)
})

// shortestKey is the fewest characters of a key.
const shortestKey = 4

// HoldingOf is what text, all of a value, is to the harness. WHAT ISN'T PLAIN ASCII IS NO PART
// OF IT: Hermes takes a letter that is none out of each variable that is a credential by its name.
func HoldingOf(text string) Holding {
	text = strings.Trim(strings.Map(func(c rune) rune {
		if c < ' ' || c > '~' {
			return -1
		}
		return c
	}, text), " ")
	small := strings.ToLower(text)
	switch {
	case text == "":
		return HoldsBlank
	case len(text) < shortestKey, slices.Contains(NoKeys, small), noKeyShape().MatchString(small):
		return HoldsText
	}
	return HoldsKey
}

// holdingWords is each [Holding] as [AskHolding]'s command says it.
var holdingWords = []string{HoldsNothing: "nothing", HoldsBlank: "blank", HoldsText: "text", HoldsKey: "key"}

// HoldingSaid is what word, of [AskHolding]'s command, says; nothing for any other.
func HoldingSaid(word string) Holding { return Holding(max(0, slices.Index(holdingWords, word))) }

// AskHolding is a command of a POSIX shell that says the name of variable and what it holds,
// NEVER ITS VALUE: [HoldingOf] of a variable that is set, once more, for one the engine may
// not read.
func AskHolding(variable string) string {
	says := func(held Holding) string { return "echo " + variable + " " + holdingWords[held] }
	quoted := make([]string, len(NoKeys))
	for i, word := range NoKeys {
		quoted[i] = "'" + word + "'"
	}
	return `if [ -z "${` + variable + `+set}" ]; then ` + says(HoldsNothing) + `; else ` +
		`v=$(printf %s "$` + variable + `" | LC_ALL=C tr -d '\001-\037\177-\377' | LC_ALL=C tr A-Z a-z); ` +
		`v=${v#"${v%%[! ]*}"}; v=${v%"${v##*[! ]}"}; ` +
		`b=${v#sk-}; [ "$b" != "$v" ] || b=${v#ghp_}; [ "$b" != "$v" ] || b=${v#hf_}; ` +
		`case "$v" in '') ` + says(HoldsBlank) + `;; ` +
		`?|??|???|` + strings.Join(quoted, "|") + `|your_here|your_*_here) ` + says(HoldsText) + `;; ` +
		`*[!x\ _-]*) case "$b" in "$v"|''|*[!x]*) ` + says(HoldsKey) + `;; *) ` + says(HoldsText) + `;; esac;; ` +
		`*x*) ` + says(HoldsText) + `;; *) ` + says(HoldsKey) + `;; esac; fi`
}

// holdingIn is [HoldingOf] with each reference in text to what of says its variable holds,
// else to its default. ONE BESIDE OTHER WORDS IS NEVER SURE to make a key of them.
func holdingIn(text string, of func(name string) Holding) Holding {
	var alone Holding
	var some bool
	rest := braced().ReplaceAllStringFunc(text, func(ref string) string {
		parts := braced().FindStringSubmatch(ref)
		if alone = of(parts[1]); alone == HoldsNothing {
			return parts[2]
		}
		some = some || alone > HoldsBlank
		return ""
	})
	switch {
	case !some && strings.TrimSpace(rest) == "" && strings.Contains(text, "${"):
		return min(alone, HoldsBlank)
	case !some:
		return HoldingOf(rest)
	case strings.TrimSpace(rest) == "" && len(braced().FindAllString(text, 2)) == 1:
		return alone
	}
	return HoldsText
}

// least is the least that any of values holds by of, nothing for none.
func least(values []string, of func(value string) Holding) Holding {
	held := HoldsNothing
	for i, value := range values {
		if one := of(value); i == 0 || one < held {
			held = one
		}
	}
	return held
}

// ownKey is a key of a person's own that a setting names by variable, or has as text.
type ownKey struct{ variable, text string }

// holding is what the key is to the harness.
func (k ownKey) holding(by Launched, between *AddressNames) Holding {
	if k.variable != "" {
		return between.holding(k.variable, by)
	}
	return holdingIn(k.text, func(name string) Holding { return between.holding(name, by) })
}

// signsItself reports whether a key of a person's own is SURE to sign p's calls, one that
// holds no less than least: one written out, or else each it names. One that nothing sets
// leaves them to another.
func (p *addressPlace) signsItself(least Holding, by Launched, between *AddressNames) bool {
	holds := func(key ownKey) bool { return key.holding(by, between) >= least }
	return slices.ContainsFunc(p.own, func(key ownKey) bool { return key.variable == "" && holds(key) }) ||
		len(p.own) > 0 && !slices.ContainsFunc(p.own, func(key ownKey) bool { return !holds(key) })
}

// keepsKeyed reports whether p's calls are signed by a key of its own at any address: AN
// ENDPOINT IS SENT WHATEVER ITS KEY SAYS, so that of a person's own local server may be short.
func (p *addressPlace) keepsKeyed(by Launched, between *AddressNames) bool {
	needs := HoldsKey
	if p.entries.byHost() {
		needs = HoldsText
	}
	return p.command || p.signsItself(needs, by, between)
}
