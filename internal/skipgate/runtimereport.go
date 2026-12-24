package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// raceWarning opens a race detector's report and raceFence is the line above
// it and the line that ends it.
const (
	raceWarning = "WARNING: DATA RACE"
	raceFence   = "=================="
)

// deaths are how the runtime begins its last words. A test can print such a
// line itself, a child's stderr passed through, so one is taken for the
// runtime's only in a binary that did not end by itself ([runtimeReports]).
var deaths = []string{"panic: ", "fatal error: ", "unexpected fault address ",
	"runtime: goroutine stack exceeds ", "SIGQUIT: quit"}

// runtimeReports is what the Go runtime said in one package's binary, read
// from the package's whole stream.
//
// NEVER BY TEST, as [read] holds everything else. The runtime writes to the
// binary's stderr and knows no test; test2json files each line under the test
// that last printed a result or a `===`, and an indented one under a parent of
// it. So one report is split over tests that had nothing to do with it, and
// what fell under one that passed was dropped: a run failed sixty tests for a
// race and said nowhere what raced.
type runtimeReports struct {
	// race is the race report being read, nil between reports, and last the
	// buffer the line before it went to, where its opening fence is.
	race []string
	last string

	// death is what the binary's tests said from the runtime's last words on,
	// and from where in each test's buffer that is. dropped is whether a test
	// it was filed under passed or skipped, so that no buffer holds it whole.
	death   []string
	from    map[string]int
	dropped bool

	// ended is whether the binary's tests ran to their end: package testing
	// then prints a bare PASS or FAIL, which no test is named for. A panic, a
	// fatal error, the timeout's own panic and an os.Exit under a test all
	// come before it, and what a TestMain says after it is the package's.
	ended bool
}

// framing is whether line is the testing package's own, saying which test
// speaks or how one ended.
func framing(line string) bool {
	return strings.HasPrefix(line, "=== ") || strings.HasPrefix(strings.TrimLeft(line, " "), "--- ")
}

// output reads one line of the package's output, filed under key (the package,
// NUL and the test, none for the package's own), and reports
// whether it is a race report's, which no buffer holds. A report that line
// ends is written to out at once, so it stands above every test failed for it.
// What another test said in the middle of one stays in it.
func (p *runtimeReports) output(out io.Writer, pkg, key, line string, buffered map[string][]string) (raced, ended bool) {
	own := strings.HasSuffix(key, "\x00")
	if verdict := strings.TrimSpace(line); own && (verdict == "PASS" || verdict == "FAIL") {
		p.ended = true
	}
	switch {
	case framing(line):
		return false, false
	case p.race != nil:
		p.race = append(p.race, line)
		if strings.HasPrefix(line, raceFence) {
			p.writeRace(out, pkg)
			return true, true
		}
		return true, false
	case strings.HasPrefix(line, raceWarning):
		if held := buffered[p.last]; len(held) > 0 && strings.TrimSpace(held[len(held)-1]) == raceFence {
			buffered[p.last] = held[:len(held)-1]
		}
		p.race = []string{raceFence + "\n", line}
		return true, false
	}
	p.last = key
	if own {
		return false, false // the package's own line, printed as it came
	}
	if p.death == nil && !slices.ContainsFunc(deaths, func(d string) bool { return strings.HasPrefix(line, d) }) {
		return false, false
	}
	if p.from == nil {
		p.from = map[string]int{}
	}
	if _, ok := p.from[key]; !ok {
		p.from[key] = len(buffered[key])
	}
	p.death = append(p.death, line)
	return false, false
}

// writeRace writes the race report read so far, in one write, so that no other
// unit's output lands inside it.
func (p *runtimeReports) writeRace(out io.Writer, pkg string) {
	fmt.Fprintf(out, "=== RACE in %s (the stacks below are its cause; a test that failed with \"race detected "+
		"during execution of test\" was only running when it was found)\n%s", short(pkg), strings.Join(p.race, ""))
	p.race = nil
}

// quiet notes that key's test passed or skipped, so its buffer is dropped.
func (p *runtimeReports) quiet(key string) {
	_, said := p.from[key]
	p.dropped = p.dropped || said
}

// end writes what is left once the package failed or its stream stopped: a
// race report cut short, which it reports, and, of a binary that did not end by
// itself, the runtime's last words where a dropped buffer held some of them,
// whole and once, so they are taken out of the buffers still held. Where every
// buffer is still held, they print there.
func (p *runtimeReports) end(out io.Writer, pkg string, buffered map[string][]string) (raced bool) {
	if p.race != nil {
		p.writeRace(out, pkg)
		raced = true
	}
	if p.dropped && !p.ended {
		fmt.Fprintf(out, "=== DIED in %s (what its tests said from the runtime's last words on, whichever "+
			"test each line was filed under)\n%s", short(pkg), strings.Join(p.death, ""))
		for key, from := range p.from {
			if held, ok := buffered[key]; ok {
				buffered[key] = held[:min(from, len(held))]
			}
		}
	}
	return raced
}
