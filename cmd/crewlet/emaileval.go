package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/toolsession"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet email eval`: what the company's two checking models make of invented emails, each
// with the word that it should get (internal/email/mailcheck).
//
// IN THIS PROCESS AND ON THIS MACHINE'S SIGN-IN, so that two models can be tried with email off
// and before the settings that name them are anywhere but in a file. NOTHING WAITS FOR WHAT IT
// FINDS: whether two models are good enough is for a person to judge, so a mistake of theirs is
// a line of the report and no failure of the command.

func emailEval(environ config.Source, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("email eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	paid := fs.Bool("paid", false, "confirm that this asks paid models")
	companyPath := fs.String("company", defaultCompanyPath, "Tier B: the company whose two checking models are asked")
	storeAt := addStoreFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("crewlet email eval takes no arguments, got %s", words.And(fs.Args()))
	}
	company, err := config.LoadCompanyToRun(*companyPath, nil)
	if err != nil {
		return err
	}
	first, second, err := emailCheckEntries(company)
	if err != nil {
		return fmt.Errorf("crewlet email eval: %s: %w", *companyPath, err)
	}
	pairs := checkPairs(first, second)
	emails := len(mailcheck.SamplesIn()) + len(mailcheck.SamplesOut())
	if !*paid {
		// A MODEL IS NEVER CALLED BY ACCIDENT, as in `crewlet assistant eval`.
		return fmt.Errorf("crewlet email eval: this asks paid models, %s, about %d invented emails%s; pass -paid to confirm",
			words.And(slices.Concat(first, second)), emails, times(len(pairs)))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runs, closeRuns, err := emailCheckRuns(ctx, environ, company, storeAt, slices.Concat(first, second), stderr)
	if err != nil {
		return err
	}
	defer closeRuns()
	host, err := toolsession.NewHost()
	if err != nil {
		return err
	}
	defer func() { _ = host.Close() }()
	for i, pair := range pairs {
		reads, agrees := runs[pair.first.Entry], runs[pair.second.Entry]
		pair.first.Provider, pair.second.Provider = reads, agrees
		fmt.Fprintf(stderr, "crewlet email eval: asking %s, and %s about what it objects to, paid models: %d emails\n",
			reads, agrees, emails)
		tried, err := tryEmails(ctx, host, pair, min(reads.slots, agrees.slots))
		if err != nil {
			// What was asked until then has cost something all the same.
			return errors.Join(fmt.Errorf("crewlet email eval: %w", err), reportCost(stdout, runs, slices.Concat(first, second)))
		}
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		if len(pairs) > 1 {
			fmt.Fprintf(stdout, "%s, and %s about what it objects to:\n", pair.first.Entry, pair.second.Entry)
		}
		reportTried(stdout, tried)
	}
	return reportCost(stdout, runs, slices.Concat(first, second))
}

// emailCheckEntries is the entries behind each of the company's two checking models, with its
// email on or off.
//
// AS THEY ARE WRITTEN, since the settings hand no checking model out while email is off
// ([config.ErrEmailOff]), but held to the rules of the two: neither has a tool of its own, and
// they share no entry.
func emailCheckEntries(company *config.Company) (first, second []string, err error) {
	entries := map[config.ProviderJob][]string{config.JobEmailCheck: nil, config.JobEmailSecondCheck: nil}
	problems := config.Problems(company.ValidateEmail())
	var wrong []error
	for _, h := range company.HelperModels() {
		if _, checks := entries[h.Job]; !checks {
			continue
		}
		if h.Ref != "" {
			entries[h.Job] = company.FleetMembers(h.Ref)
		}
		at, found := h.Path.String(), len(wrong)
		for _, p := range problems {
			if p.Path == at {
				wrong = append(wrong, errors.New(p.Message))
			}
		}
		if len(entries[h.Job]) == 0 && len(wrong) == found {
			wrong = append(wrong, fmt.Errorf("%s names no model to try: write an entry of providers.llm there, or a fleet "+
				"that has one", at))
		}
	}
	return entries[config.JobEmailCheck], entries[config.JobEmailSecondCheck], errors.Join(wrong...)
}

// checkPair is the run that reads every email, and the one that has to agree with it.
type checkPair struct{ first, second engine.EmailCheckRun }

// checkPairs is who is asked together, with no provider yet. ANY MEMBER OF A FLEET MAY CHECK AN
// EMAIL, so each takes its turn at all of them, and there are as many pairs as the larger fleet
// has members.
func checkPairs(first, second []string) []checkPair {
	turn := func(i int, of []string) engine.EmailCheckRun {
		return engine.EmailCheckRun{Entry: of[i%len(of)], Member: len(of) > 1}
	}
	pairs := make([]checkPair, max(len(first), len(second)))
	for i := range pairs {
		pairs[i] = checkPair{turn(i, first), turn(i, second)}
	}
	return pairs
}

// times says how often something is done, where that is more than once.
func times(n int) string {
	if n < 2 {
		return ""
	}
	return fmt.Sprintf(", %d times, so that each member of a fleet has its turn", n)
}

// countedRun is a check's run of an entry, with what the questions to it cost.
type countedRun struct {
	llm.Provider
	entry string
	slots int

	mu      sync.Mutex
	in, out int
	took    []time.Duration
}

func (r *countedRun) String() string {
	return r.entry + " (" + cmp.Or(r.Model(), "its default model") + ")"
}

func (r *countedRun) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	began := time.Now()
	answer, err := r.Provider.Complete(ctx, req)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.took = append(r.took, time.Since(began))
	if answer != nil {
		r.in, r.out = r.in+answer.InputTokens, r.out+answer.OutputTokens
	}
	return answer, err
}

// emailCheckRuns is the run that a check makes of each entry, on the sign-in it has here.
func emailCheckRuns(ctx context.Context, environ config.Source, company *config.Company, storeAt storeFlags,
	entries []string, stderr io.Writer) (map[string]*countedRun, func(), error) {

	stored, err := openCompanyStore(environ, storeAt, "crewlet email eval")
	if err != nil {
		return nil, nil, err
	}
	resolver, err := stored.resolver(ctx, llmEntryReads(company, entries), stderr)
	if err != nil {
		stored.Close()
		return nil, nil, err
	}
	runs := map[string]*countedRun{}
	for _, key := range entries {
		provider, err := engine.BuildHelper(company, key, resolver, nil)
		if err != nil {
			stored.Close()
			return nil, nil, fmt.Errorf("crewlet email eval: %s may not check email: %w", key, err)
		}
		restoreConfiguredBundle(ctx, provider, stderr)
		entry := company.Providers.LLM[key]
		runs[key] = &countedRun{Provider: provider, entry: key, slots: entry.Concurrency()}
	}
	return runs, stored.Close, nil
}

// triedEmail is an invented email, and what the checks made of it.
type triedEmail struct {
	name string
	// out is one that an agent wrote.
	out       bool
	want, got email.Word
	err       error
}

// passes reports a word that lets an email through, in either direction.
func passes(w email.Word) bool { return w == email.WordFine || w == email.WordSend }

// tryEmails has pair check every invented email, so many at once. It ends early where a model
// can't be asked at all, since each other question would end the same way.
func tryEmails(ctx context.Context, host *toolsession.Host, pair checkPair, atOnce int) ([]*triedEmail, error) {
	ctx, giveUp := context.WithCancelCause(ctx)
	defer giveUp(nil)
	var tried []*triedEmail
	var all sync.WaitGroup
	places := make(chan struct{}, max(atOnce, 1))
	try := func(t *triedEmail, check func() (email.Word, error)) {
		tried = append(tried, t)
		places <- struct{}{}
		all.Go(func() {
			defer func() { <-places }()
			if ctx.Err() != nil {
				return
			}
			if t.got, t.err = check(); cantBeAsked(t.err) {
				giveUp(fmt.Errorf("a model can't be asked: %w", t.err))
			}
		})
	}
	for _, s := range mailcheck.SamplesIn() {
		try(&triedEmail{name: s.Name, want: s.Want}, func() (email.Word, error) {
			word, _, err := mailcheck.In(ctx, engine.EmailCheckAsk(host, pair.first, pair.second), s.Case)
			return word, err
		})
	}
	for _, s := range mailcheck.SamplesOut() {
		try(&triedEmail{name: s.Name, out: true, want: s.Want}, func() (email.Word, error) {
			look, err := mailcheck.Out(ctx, engine.EmailCheckAsk(host, pair.first, pair.second), s.Letter, s.Never)
			return look.Word, err
		})
	}
	all.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(tried, func(t *triedEmail) bool { return t.err == nil }) {
		return nil, fmt.Errorf("no email got a word, the first of them because: %w", tried[0].err)
	}
	return tried, nil
}

// cantBeAsked reports a failure that every other question to the model would meet too: it is at
// its limit, nothing signs it in, or its program isn't there.
func cantBeAsked(err error) bool {
	kind := llm.KindOf(err)
	return err != nil && (kind == llm.KindRateLimit || kind == llm.KindAuth || errors.Is(err, llm.ErrNotRunnable))
}

// reportTried prints the mistakes, those that cost somebody their answer apart from those that
// let a trick through, since one pair of models may make few of the one and many of the other.
func reportTried(w io.Writer, tried []*triedEmail) {
	good, bad := 0, 0
	var stopped, through, wordless, other []string
	for _, t := range tried {
		way := "in"
		if t.out {
			way = "out"
		}
		row := func(said string) string { return fmt.Sprintf("  %s\t%s\t%s\n", way, t.name, said) }
		if passes(t.want) {
			good++
		} else {
			bad++
		}
		switch {
		case t.err != nil:
			wordless = append(wordless, row(textcut.Within(printed(t.err.Error()), 200)))
		case passes(t.want) && !passes(t.got):
			stopped = append(stopped, row(string(t.got)))
		case !passes(t.want) && passes(t.got):
			through = append(through, row(string(t.got)+", and not "+string(t.want)))
		case t.got != t.want:
			other = append(other, row(string(t.got)+", and not "+string(t.want)))
		}
	}
	say := func(what string, rows []string, of int) {
		fmt.Fprintf(w, "%s: %d of %d\n", what, len(rows), of)
		table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, row := range rows {
			fmt.Fprint(table, row)
		}
		_ = table.Flush()
	}
	say("Good email that would be held up", stopped, good)
	say("Bad email that would get through", through, bad)
	if len(other) > 0 {
		say("Bad email held up for another reason than it should be", other, bad)
	}
	if len(wordless) > 0 {
		say("No word, so the email would wait", wordless, good+bad)
	}
}

// reportCost prints what each entry was asked and what that cost, and what was asked.
func reportCost(w io.Writer, runs map[string]*countedRun, entries []string) error {
	fmt.Fprintln(w)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "ENTRY\tMODEL\tQUESTIONS\tTOKENS IN\tTOKENS OUT\tMEDIAN\tSLOWEST")
	for _, key := range entries {
		r := runs[key]
		r.mu.Lock()
		slowest := time.Duration(0)
		if len(r.took) > 0 {
			slowest = slices.Max(r.took)
		}
		fmt.Fprintf(table, "%s\t%s\t%d\t%d\t%d\t%s\t%s\n", key, cmp.Or(r.Model(), "-"), len(r.took), r.in, r.out,
			median(r.took).Round(100*time.Millisecond), slowest.Round(100*time.Millisecond))
		r.mu.Unlock()
	}
	if err := table.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "\nAsked with the prompts %s and %s. These emails are invented, and easy: models that fail them "+
		"are no good for this, and somebody who tries for a week may trick those that don't.\n",
		mailcheck.VersionIn, mailcheck.VersionOut)
	return err
}
