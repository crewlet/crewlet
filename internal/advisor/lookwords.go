package advisor

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/redact"
)

// WHAT A LOOK SAYS IS CHECKED AGAINST WHAT IT WAS SHOWN. It reads errors and other records
// that can quote anybody (a vendor's answer, a page, a message), and its words are read as
// the Advisor's own. So they carry no address and no credential, repeat nobody at length,
// and name no number or record that was not there to read. Words that do are sent back with
// why, and are not kept where they come back the same: the outcome then stands without them.

// The bounds of a look's words.
const (
	// MaxCauseBytes and MaxCauseSentences bound what it says causes a finding, as an
	// explanation is bounded; MaxAdviceBytes bounds what it says to do about it, one
	// sentence.
	MaxCauseBytes     = MaxExplanationBytes
	MaxCauseSentences = MaxExplanationSentences
	MaxAdviceBytes    = 400
	// maxEchoed is how many words in a row it may share with what somebody else said: a
	// name or a phrase fits, a sentence of theirs does not.
	maxEchoed = 7
)

// Shown is what a look was shown: the engine's own words, which it may say again, and what
// it read, whose words may be anybody's.
type Shown struct {
	numbers, records map[string]bool
	engine, read     strings.Builder
}

// NewShown is what a look into findings starts from: their own words.
func NewShown(findings []Lookable) *Shown {
	s := &Shown{numbers: map[string]bool{}, records: map[string]bool{}}
	for _, f := range findings {
		s.Engine(strings.Join([]string{f.Title, f.Why, f.Item, f.Offered, f.Subject.Name}, "\n"))
		for _, fact := range f.Facts {
			s.number(float64(fact.Value))
		}
		for _, r := range f.Records {
			s.records[r.ID] = true
		}
	}
	return s
}

// Engine adds words of the engine's own: a finding's, or a page's of its documentation. An
// answer that says the look's own question again is none, since it would vouch for whatever
// the question held.
func (s *Shown) Engine(text string) {
	s.cites(text)
	s.engine.WriteString(inWords(text))
}

// Read adds an answer the look read.
func (s *Shown) Read(answer any) error {
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	s.value(decoded)
	return nil
}

// value adds one value of an answer and all it holds.
func (s *Shown) value(v any) {
	switch v := v.(type) {
	case string:
		s.cites(v)
		s.read.WriteString(inWords(v))
	case float64:
		s.number(v)
	case []any:
		for _, each := range v {
			s.value(each)
		}
	case map[string]any:
		for key, each := range v {
			s.cites(key)
			s.value(each)
		}
	}
}

// cites adds the numbers and records text names.
func (s *Shown) cites(text string) {
	for _, id := range recordShaped().FindAllString(text, -1) {
		s.records[id] = true
	}
	for _, n := range numbersOf(text) {
		s.numbers[n] = true
	}
}

// number adds every way words say n: as it is, as a share in percent, and as a size.
func (s *Shown) number(n float64) {
	said := func(v float64, units ...string) {
		for _, places := range []int{0, 1} {
			for _, unit := range append(units, "") {
				s.numbers[trimmed(strconv.FormatFloat(v, 'f', places, 64))+unit] = true
			}
		}
	}
	if n == math.Trunc(n) && math.Abs(n) < 1<<53 {
		for _, each := range spellings(int64(n)) {
			s.numbers[each] = true
		}
	} else {
		s.numbers[strconv.FormatFloat(n, 'f', -1, 64)] = true
		said(n)
	}
	if n > 0 && n < 1 {
		said(n * 100)
	}
	for _, thousand := range []float64{1000, 1024} {
		for step, size := 0, n/thousand; size >= 1; step, size = step+1, size/thousand {
			said(size, []string{"K", "M"}[min(step, 2):min(step+1, 2)]...)
		}
	}
}

// Check answers why l, what a look says of f, may not be kept: its outcome with too little
// or too much said for it, or words that are not plain, not its own, or cite what the look
// was not shown. An advised value was never read, so an advice's numbers are not asked
// about.
func (s *Shown) Check(l Looked) error {
	switch {
	case !l.Outcome.Valid():
		return fmt.Errorf("%w: %q is no outcome", ErrUngrounded, l.Outcome)
	case l.Cause == "" && l.Outcome != LookUnclear:
		return fmt.Errorf("%w: it gives no cause", ErrUngrounded)
	case l.Advice == "" && (l.Outcome == LookSetting || l.Outcome == LookByHand):
		return fmt.Errorf("%w: it gives no advice, and a person is to act on it", ErrUngrounded)
	case l.Advice != "" && l.Outcome == LookPassed:
		return fmt.Errorf("%w: what has passed needs no advice", ErrUngrounded)
	}
	if l.Cause != "" {
		if err := plain(l.Cause, MaxCauseBytes, MaxCauseSentences); err != nil {
			return fmt.Errorf("the cause: %w", err)
		}
		if err := citesOnly(l.Cause, func(n string) bool { return s.numbers[n] },
			func(id string) bool { return s.records[id] }); err != nil {
			return fmt.Errorf("the cause: %w", err)
		}
		if err := s.OwnWords(l.Cause); err != nil {
			return fmt.Errorf("the cause: %w", err)
		}
	}
	if l.Advice != "" {
		if err := plain(l.Advice, MaxAdviceBytes, 1); err != nil {
			return fmt.Errorf("the advice: %w", err)
		}
		if err := s.OwnWords(l.Advice); err != nil {
			return fmt.Errorf("the advice: %w", err)
		}
	}
	return nil
}

// OwnWords refuses text that is not all text, sends its reader somewhere, holds what looks
// like a credential, or says at length what somebody else said.
func (s *Shown) OwnWords(text string) error {
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return fmt.Errorf("%w: it holds a character that is no text", ErrUngrounded)
	}
	if at := s.address(text); at != "" {
		return fmt.Errorf("%w: it names an address, %s: say what it is instead", ErrUngrounded, at)
	}
	if redact.Secrets(text) != text {
		return fmt.Errorf("%w: it holds what looks like a credential", ErrUngrounded)
	}
	said := strings.Fields(inWords(text))
	for i := 0; i+maxEchoed < len(said); i++ {
		row := " " + strings.Join(said[i:i+maxEchoed+1], " ") + " "
		if strings.Contains(s.read.String(), row) && !strings.Contains(s.engine.String(), row) {
			return fmt.Errorf("%w: %q is word for word what it read: say it in your own words", ErrUngrounded,
				strings.TrimSpace(row))
		}
	}
	return nil
}

// dottedShaped is a name of two parts or more with a dot between them, with whatever runs on
// behind it: a host, a setting, a file. Compiled at first use, as [recordShaped] is.
var dottedShaped = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`[\p{L}\p{N}_-]+(?:\.[\p{L}\p{N}_-]+)+/?`)
})

// fileEndings end the names of files the engine and its host keep and of the engine's own
// source, none of them an end a host's name has.
var fileEndings = []string{"conf", "crt", "csr", "db", "env", "go", "js", "json", "key", "log", "mjs", "pem", "sock",
	"sql", "toml", "yaml", "yml"}

// address is the first thing in text that leads somewhere: a mail address or a login, an IP
// address, or a host's name. A setting and a file are none, nor is a name the engine's own
// words hold, such as a node's.
func (s *Shown) address(text string) string {
	for _, word := range strings.Fields(text) {
		if strings.Contains(word, "@") {
			return word
		}
	}
	for _, name := range dottedShaped().FindAllString(text, -1) {
		parts := strings.Split(strings.TrimSuffix(name, "/"), ".")
		last := strings.ToLower(parts[len(parts)-1])
		numeric := !slices.ContainsFunc(parts, func(p string) bool { return strings.Trim(p, "0123456789") != "" })
		switch {
		case numeric && len(parts) == 4:
			return name
		case len(last) < 2 || strings.ContainsFunc(last, func(r rune) bool { return !unicode.IsLetter(r) }):
			// NO HOST ENDS SO: a version, an abbreviation, a setting with an underscore.
		case strings.HasSuffix(name, "/"):
			return name
		case slices.Contains(fileEndings, last), config.NamesSetting(name),
			strings.Contains(s.engine.String(), " "+strings.ToLower(name)+" "):
		default:
			return name
		}
	}
	return ""
}

// inWords is text as its words in lower case, without the marks around them, one space
// between two and one at each end; "" where it has none.
func inWords(text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), unicode.IsSpace)
	for i, w := range words {
		words[i] = strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	}
	words = slices.DeleteFunc(words, func(w string) bool { return w == "" })
	if len(words) == 0 {
		return ""
	}
	return " " + strings.Join(words, " ") + " "
}
