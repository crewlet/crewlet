package advisor

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/redact"
)

// WHAT A LOOK SAYS IS CHECKED AGAINST WHAT IT WAS SHOWN. It reads errors and other records
// that can quote anybody (a vendor's answer, a page, a message), and its words are read as
// the Advisor's own. So they carry no address, no telephone number and no credential, repeat
// nobody at length, and name no number or record that was not there to read. Words that do
// are sent back with why, and are not kept where they come back the same: the outcome then
// stands without them.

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
	// company is whose settings it may name.
	company *config.Company
	// numbers is each way to say a number it was shown, true where the engine's own words
	// say it or a value of an answer is it, false where only somebody's words do.
	numbers map[string]bool
	records map[string]bool
	// names is each address, file and other dotted name of the engine's own words, in lower
	// case.
	names        map[string]bool
	engine, read strings.Builder
}

// NewShown is what a look into findings starts from: their own words, and what company's
// servers go by. What a model wrote of a finding is what it made of others' words, so it
// vouches for none.
func NewShown(company *config.Company, servers []string, findings []Lookable) *Shown {
	s := &Shown{company: company, numbers: map[string]bool{}, records: map[string]bool{}, names: map[string]bool{}}
	for _, id := range servers {
		s.Engine(id)
		s.names[strings.ToLower(id)] = true
	}
	for _, f := range findings {
		s.vouch(string(f.Class))
		words := strings.Join([]string{f.Title, f.Why, f.Item, f.Offered, f.Subject.Name}, "\n")
		if f.Source == SourceModel {
			s.value(words)
		} else {
			s.Engine(words)
		}
		for _, fact := range f.Facts {
			s.number(float64(fact.Value), true)
			if fact.Was != nil {
				s.number(float64(*fact.Was), true)
			}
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
	s.cites(text, true)
	s.vouch(text)
	s.engine.WriteString(inWords(text))
}

// Source adds lines of a file of the engine's own source, which are its own words. Code is full
// of dotted names that anybody may own as a host's (time.now), so they vouch for the file's
// name and for none of theirs.
func (s *Shown) Source(file, lines string) {
	s.vouch(file)
	s.cites(lines, true)
	s.engine.WriteString(inWords(lines))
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
		s.cites(v, false)
		s.read.WriteString(inWords(v))
	case float64:
		s.number(v, true)
	case []any:
		for _, each := range v {
			s.value(each)
		}
	case map[string]any:
		for key, each := range v {
			s.cites(key, false)
			s.value(each)
		}
	}
}

// cites adds the numbers and records text names, own where the text is the engine's. A
// count somebody wrote out whole may be said as a size, as a value's is; what they wrote as
// a record may be a telephone number, and is none.
func (s *Shown) cites(text string, own bool) {
	text = asRead(text)
	for _, id := range recordShaped().FindAllString(text, -1) {
		if own || !dialled(id) {
			s.records[id] = true
		}
	}
	for _, n := range numbersOf(text) {
		s.says(n, own)
		if whole, err := strconv.ParseInt(strings.ReplaceAll(n, ",", ""), 10, 64); err == nil && whole >= 10_000 {
			s.number(float64(whole), own)
		}
	}
}

// says adds one way to say a number.
func (s *Shown) says(n string, own bool) { s.numbers[n] = own || s.numbers[n] }

// number adds every way words say n: as it is, as a share in percent, and as a size.
func (s *Shown) number(n float64, own bool) {
	said := func(v float64, units ...string) {
		for _, places := range []int{0, 1} {
			for _, unit := range append(units, "") {
				s.says(trimmed(strconv.FormatFloat(v, 'f', places, 64))+unit, own)
			}
		}
	}
	if n == math.Trunc(n) && math.Abs(n) < 1<<53 {
		for _, each := range spellings(int64(n)) {
			s.says(each, own)
		}
	} else {
		s.says(strconv.FormatFloat(n, 'f', -1, 64), own)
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
// was not shown.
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
		if err := s.words(l.Cause, MaxCauseBytes, MaxCauseSentences, s.saysNumber,
			func(id string) bool { return s.records[id] }); err != nil {
			return fmt.Errorf("the cause: %w", err)
		}
	}
	if l.Advice != "" {
		// AN ADVISED VALUE WAS NEVER READ, so an advice's numbers are not asked about but for
		// those a telephone has, nor are the names regions and models go by (eu-west-1).
		if err := s.words(l.Advice, MaxAdviceBytes, 1, func(n string) bool {
			return digitsIn(n) < longDigits || s.saysNumber(n) || l.Outcome == LookSetting && wholeMegabytes(n)
		}, func(id string) bool {
			return s.records[id] || id == strings.ToLower(id) && !isUUID(id) && !dialled(id)
		}); err != nil {
			return fmt.Errorf("the advice: %w", err)
		}
	}
	return nil
}

// wholeMegabytes reports whether n is a size as a setting takes one, of either kind.
func wholeMegabytes(n string) bool {
	size, err := strconv.ParseInt(strings.ReplaceAll(n, ",", ""), 10, 64)
	return err == nil && (size%1_000_000 == 0 || size%(1<<20) == 0)
}

// saysNumber reports whether the look was shown n: by anybody, or by the engine where it is
// as long as a telephone number.
func (s *Shown) saysNumber(n string) bool {
	own, shown := s.numbers[n]
	return shown && (own || digitsIn(n) < longDigits)
}

// words refuses text that is not plain, cites what number or record does not hold for, or is
// not the look's own.
func (s *Shown) words(text string, maxBytes, maxSentences int, number, record func(string) bool) error {
	if err := plain(text, maxBytes, maxSentences); err != nil {
		return err
	}
	if err := s.ownWords(text); err != nil {
		return err
	}
	return citesOnly(asRead(text), number, record)
}

// ownWords refuses text that is not all text, sends its reader somewhere, holds what looks
// like a credential, or says at length what somebody else said.
func (s *Shown) ownWords(text string) error {
	said := asRead(text)
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) ||
		strings.ContainsFunc(said, func(r rune) bool { return r > unicode.MaxASCII && unicode.IsDigit(r) }) {
		return fmt.Errorf("%w: it holds a character that is no text, or a digit that is none of 0 to 9", ErrUngrounded)
	}
	if at := s.address(said); at != "" {
		return fmt.Errorf("%w: %s is an address, or a name that no setting and none of Crewlet's own words has: "+
			"say what it is instead", ErrUngrounded, at)
	}
	if number := s.telephone(said); number != "" {
		return fmt.Errorf("%w: %s reads as a telephone number: leave it out", ErrUngrounded, number)
	}
	if redact.Secrets(said) != said {
		return fmt.Errorf("%w: it holds what looks like a credential", ErrUngrounded)
	}
	words := strings.Fields(inWords(text))
	for i := 0; i+maxEchoed < len(words); i++ {
		row := " " + strings.Join(words[i:i+maxEchoed+1], " ") + " "
		if strings.Contains(s.read.String(), row) && !strings.Contains(s.engine.String(), row) {
			return fmt.Errorf("%w: %q is word for word what it read: say it in your own words", ErrUngrounded,
				strings.TrimSpace(row))
		}
	}
	return nil
}

// inWords is text, as [asRead] reads it, as its words in lower case, without the marks
// around them, one space between two and one at each end; "" where it has none.
func inWords(text string) string {
	words := strings.FieldsFunc(strings.ToLower(asRead(text)), unicode.IsSpace)
	for i, w := range words {
		words[i] = strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	}
	words = slices.DeleteFunc(words, func(w string) bool { return w == "" })
	if len(words) == 0 {
		return ""
	}
	return " " + strings.Join(words, " ") + " "
}
