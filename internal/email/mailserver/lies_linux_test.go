package mailserver

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// A proof and a reading that there can be, as their processes say them. Each copy begins with
// the remarks in aCopy.
const (
	aProof   = `{"result":{"writer":"ada@example.com","proven":"no","reason":"unproven","both":"no","spf":{"verdict":"none","aligned":"no"}}}`
	aReading = `{"text":"` + aCopy + `Hello"}`
	aCopy    = `⟦subject⟧ Hello\n\n⟦text⟧\n`
)

// opens has a server open an email for a job, and is what came of it.
func opens(t testing.TB, s *Server, job Job, email string) (any, error) {
	t.Helper()
	f := fileOf(t, email)
	if job == JobProof {
		return s.Prove(t.Context(), envelope(), f)
	}
	return s.Read(t.Context(), f)
}

// ONE LIE ENDS THE PROCESS, and the email that it was about is refused: nothing it said before
// counts, and nobody hears its words.
func TestEveryLieEndsTheProcess(t *testing.T) {
	ask := func(kind, name string) string {
		return `say {"ask":{"kind":"` + kind + `","name":"` + name + `"}}` + "\nhear\n"
	}
	every := map[string]string{ // for either job
		"nothing":        "leave",
		"a stream":       "stream " + theirs,
		"another shape":  `say {"` + theirs + `":1}`,
		"no object":      `say "` + theirs + `"`,
		"one name twice": `say {"result":null,"result":null}`,
		"much too much":  `say {"result":[` + strings.Repeat("{},", 1<<17) + `{}]}`,
	}
	for job, lies := range map[Job]map[string]string{
		JobProof: {
			"a proof that proves too much": `say {"result":{"writer":"ada@example.com","proven":"yes","domain":"example.com","both":"no","spf":{"verdict":"none","aligned":"no"}}}`,
			"a proof of another domain":    `say {"result":{"writer":"ada@example.com","proven":"yes","domain":"example.org","both":"no","spf":{"domain":"example.com","verdict":"pass","aligned":"yes"}}}`,
			"a reading":                    "say " + aReading,
			"a proof with a word too many": `say {"result":{"writer":"ada@example.com","proven":"no","reason":"unproven","both":"no","spf":{"verdict":"none","aligned":"no","why":"` + theirs + `"}}}`,
			"fewer lines than none":        strings.Replace("say "+aProof, `}}}`, `}},"received":-1}`, 1),
			"more lines than fit":          strings.Replace("say "+aProof, `}}}`, `}},"received":100000}`, 1),
			"a look around":                ask("ptr", "10.0.0.5") + "say " + aProof,
			"a name that is none":          ask("txt", theirs) + "say " + aProof,
			"too many questions":           strings.Repeat(ask("txt", "example.com."), mailproof.MaxQuestions+1) + "say " + aProof,
			"nothing in it":                `say {}`,
			"too long a question":          `say {"ask":{"kind":"txt","name":"` + strings.Repeat("a", 10_000) + `"}}`,
		},
		JobReading: {
			"a proof":                "say " + aProof,
			"a text that is none":    `say {"text":"` + aCopy + `a\u0007b"}`,
			"a text without an end":  `say {"text":"` + aCopy + strings.Repeat("a", 101<<10) + `"}`,
			"broken and whole":       `say {"broken":"header","text":"` + theirs + `"}`,
			"a reason there is not":  `say {"broken":"` + theirs + `"}`,
			"too many files":         `say {"text":"` + aCopy + `","files":[` + strings.Repeat("{},", 5_000) + `{}]}`,
			"a question":             ask("txt", "example.com."),
			"a stream in its middle": "stream " + theirs + "\nsay " + aReading,
		},
	} {
		for name, script := range every {
			lies[name] = script
		}
		for name, script := range lies {
			t.Run(string(job)+"/"+name, func(t *testing.T) {
				t.Parallel()
				z := dns(map[string][]string{"TXT example.com.": {"v=spf1 -all"}})
				s := played(t, Options{Names: z})
				got, err := opens(t, s, job, script)
				var bad *Broken
				if !errors.As(err, &bad) || *bad != (Broken{job, WhyLied}) {
					t.Errorf("it comes to %+v, %v, want a lie", got, err)
				}
				if strings.Contains(fmt.Sprint(got, err), theirs) {
					t.Errorf("it says %+v, %v", got, err)
				}
				for _, asked := range z.questions() {
					if asked != "TXT example.com." {
						t.Errorf("the DNS is asked %q", asked)
					}
				}
			})
		}
	}
	t.Run("the truth", func(t *testing.T) {
		s := played(t, Options{Names: dns(nil)})
		if r, err := opens(t, s, JobProof, ask("txt", "example.com.")+"say "+aProof); err != nil || !r.(mailproof.Result).Valid() {
			t.Errorf("a proof is %+v, %v", r, err)
		}
		if m, err := opens(t, s, JobReading, "say "+aReading); err != nil {
			t.Errorf("a reading is %+v, %v", m, err)
		}
	})
}

// A PROCESS THAT GOES BEFORE ITS ANSWER COMES has no result, whatever it said in between: to
// take that for one would end the engine itself, for whoever got into one process.
func TestAProcessThatDoesNotWaitForItsAnswer(t *testing.T) {
	h := held()
	came := proves(t.Context(), t, played(t, Options{Names: h}), strings.TrimSuffix(asksOnce, "hear\n")+"say {}\nexit")
	<-h.asked
	ended(t)
	close(h.answers)
	var bad *Broken
	if err := <-came; !errors.As(err, &bad) || *bad != (Broken{JobProof, WhyLied}) {
		t.Errorf("it comes to %v, want a lie", err)
	}
}

// A PROCESS THAT WAS BROKEN INTO SAYS NO MORE OF A DELIVERY THAN CAN BE: not that an email is
// there which it never had, and from when it has had it not that nothing is.
func TestALieAboutADelivery(t *testing.T) {
	const (
		wants     = `say {"wants":true}` + "\ntake\n"
		delivered = `say {"result":{"Outcome":"delivered","Step":"message","Code":250}}`
		later     = `say {"result":{"Outcome":"later","Step":"rcpt","Code":450}}`
		encrypted = `say {"result":{"Outcome":"later","Step":"hello","Code":450,"Encrypted":true}}`
	)
	unsure := smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}
	for name, c := range map[string]struct {
		script string
		want   smtptalk.Result
	}{
		"nothing":                                  {"leave", smtptalk.Result{}},
		"another shape":                            {`say {"` + theirs + `":1}`, smtptalk.Result{}},
		"delivered, before it had the email":       {delivered, smtptalk.Result{}},
		"unsure, before it had the email":          {`say {"result":{"Outcome":"unsure","Step":"message"}}`, smtptalk.Result{}},
		"a step behind the one it asked at":        {`say {"result":{"Outcome":"later","Step":"message"}}`, smtptalk.Result{}},
		"a hello":                                  {`say {"result":{"Outcome":"greeted","Step":"hello","Code":250}}`, smtptalk.Result{}},
		"a result that there cannot be":            {`say {"result":{"Outcome":"delivered","Step":"message","Code":550}}`, smtptalk.Result{}},
		"two things at once":                       {`say {"wants":true,"unfit":true}`, smtptalk.Result{}},
		"a wish with a result":                     {`say {"wants":true,"result":{"Outcome":"later","Step":"rcpt","Code":450}}`, smtptalk.Result{}},
		"no wish":                                  {`say {}`, smtptalk.Result{}},
		"nothing any more, with the email":         {wants + "leave", unsure},
		"a wish for it once more":                  {wants + wants + delivered, unsure},
		"a step before the one it asked at":        {wants + later, unsure},
		"another shape, with the email":            {wants + `say {"` + theirs + `":1}`, unsure},
		"delivered, with the answer to no message": {wants + `say {"result":{"Outcome":"delivered","Step":"message","Code":354}}`, unsure},
		"one that falls over the email":            {wants + "panic " + theirs, unsure},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := played(t, Options{})
			its, mine := connected(t)
			got, err := s.Deliver(t.Context(), its, smtptalk.Delivery{Name: c.script, To: address(t, "ann@example.org"), Message: strings.NewReader("Hello\r\n")})
			if got != c.want || (err == nil) != (c.want != smtptalk.Result{}) || strings.Contains(fmt.Sprint(got, err), theirs) {
				t.Errorf("it comes to %+v, %v, want %+v", got, err, c.want)
			}
			if n, err := mine.Read(make([]byte, 1)); n > 0 || err == nil {
				t.Errorf("the connection is still open (%d bytes, %v)", n, err)
			}
		})
	}
	t.Run("an answer to an email that is not there yet", func(t *testing.T) {
		s := played(t, Options{})
		for result, can := range map[string]bool{`{"Outcome":"refused","Step":"message","Code":550}`: false, `{"Outcome":"later","Step":"message","Code":451}`: false,
			`{"Outcome":"unsure","Step":"message"}`: false, `{"Outcome":"later","Step":"message"}`: true} {
			its, _ := connected(t)
			d := smtptalk.Delivery{Name: `say {"wants":true}` + "\nsay " + `{"result":` + result + `}`, To: address(t, "ann@example.org"),
				Message: strings.NewReader(long)}
			if got, err := s.Deliver(t.Context(), its, d); (err == nil) != can {
				t.Errorf("%s comes to %+v, %v", result, got, err)
			}
		}
	})
	t.Run("a hello that went too far", func(t *testing.T) {
		s := played(t, Options{})
		for _, script := range []string{later, `say {"wants":true}`, delivered, encrypted} {
			its, _ := connected(t)
			if got, err := s.Greet(t.Context(), its, script); err == nil || got != (smtptalk.Result{}) {
				t.Errorf("%s comes to %+v, %v", script, got, err)
			}
		}
	})
	t.Run("encryption where none was to be", func(t *testing.T) {
		s := played(t, Options{})
		for _, script := range []string{encrypted, `say {"result":{"Outcome":"later","Step":"encrypt","EncryptionFailed":true}}`} {
			for plain, want := range map[bool]smtptalk.Outcome{false: smtptalk.Later, true: ""} {
				its, _ := connected(t)
				d := smtptalk.Delivery{Name: script, To: address(t, "ann@example.org"), Message: strings.NewReader(""), Plain: plain}
				if got, err := s.Deliver(t.Context(), its, d); got.Outcome != want || (err == nil) == plain {
					t.Errorf("%s, plain %t, comes to %+v, %v", script, plain, got, err)
				}
			}
		}
	})
	t.Run("a relay's hello, which the engine has heard itself", func(t *testing.T) {
		s := played(t, Options{})
		for script, can := range map[string]bool{encrypted: false, `say {"result":{"Outcome":"later","Step":"greeting","Code":421}}`: false,
			`say {"result":{"Outcome":"later","Step":"hello","Code":450}}`: false, `say {"result":{"Outcome":"later","Step":"encrypt"}}`: false,
			`say {"result":{"Outcome":"later","Step":"rcpt","Code":450,"Encrypted":true}}`: false, later: true} {
			c, _ := connected(t)
			if got, err := s.Carry(t.Context(), c, smtptalk.Delivery{Name: script, To: address(t, "ann@example.org"), Message: strings.NewReader("")}); (err == nil) != can || got.Encrypted != can {
				t.Errorf("%s comes to %+v, %v", script, got, err)
			}
		}
	})
	t.Run("the truth", func(t *testing.T) {
		s := played(t, Options{})
		its, _ := connected(t)
		d := smtptalk.Delivery{Name: wants + delivered, To: address(t, "ann@example.org"), Message: strings.NewReader("Hello\r\n")}
		if got, err := s.Deliver(t.Context(), its, d); err != nil || got.Outcome != smtptalk.Delivered {
			t.Errorf("a delivery is %+v, %v", got, err)
		}
	})
}

// Whatever a process says, one thing after the other, what comes of it is a result there can
// be or a refusal, and the server goes on.
func TestWhateverAProcessSays(t *testing.T) {
	things := []string{
		`say {"ask":{"kind":"txt","name":"example.com."}}` + "\nhear", `say {"ask":{"kind":"ip4","name":"db.internal."}}` + "\nhear",
		`say {"ask":{"kind":"mx","name":"x."},"received":1}`, `say {"ask":null}`, `say {"received":7}`, "say " + aProof, "say " + aReading,
		`say {}`, `say []`, `say null`, `say 0`, `say {"result":{}}`, `say {"result":{"proven":"unknown","both":"unknown","reason":"private_client"}}`,
		`say {"broken":"header"}`, `say {"text":""}`, `say {"text":"` + aCopy + `","signs":[{"kind":"tag_letters","count":1}]}`, `say {"wants":true}`,
		"stream x", "stream ", "note " + theirs, "leave",
	}
	random := rand.New(rand.NewPCG(1, 2))
	s := played(t, Options{Names: dns(nil)})
	came := map[bool]int{}
	for range 40 {
		var script strings.Builder
		for range 1 + random.IntN(4) {
			script.WriteString(things[random.IntN(len(things))] + "\n")
		}
		job := []Job{JobProof, JobReading}[random.IntN(2)]
		got, err := opens(t, s, job, script.String())
		var bad *Broken
		switch {
		case err != nil && !errors.As(err, &bad):
			t.Errorf("%s of %q: %v", job, script.String(), err)
		case err == nil && job == JobProof && !got.(mailproof.Result).Valid():
			t.Errorf("%q is the proof %+v", script.String(), got)
		}
		came[err == nil]++
	}
	if came[true] == 0 || came[false] == 0 {
		t.Errorf("of forty scripts %d came to a result and %d to none", came[true], came[false])
	}
	if _, err := opens(t, s, JobReading, "say "+aReading); err != nil {
		t.Errorf("after all that a reading is %v", err)
	}
}
