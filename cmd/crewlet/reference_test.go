package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/reference"
)

// THE COMMAND PRINTS THE PAGE AND NOTHING ELSE: the docs site's build puts its
// stdout into the page as it comes and publishes its hash, so a banner, a log
// line or a dropped newline would reach every reader.
func TestReferencePrintsExactlyThePage(t *testing.T) {
	t.Parallel()
	for _, page := range reference.Pages() {
		want, err := reference.Render(page)
		if err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		if err := run([]string{"reference", page}, &out, &errs); err != nil {
			t.Fatalf("reference %s: %v (%s)", page, err, errs.String())
		}
		if out.String() != want {
			t.Errorf("reference %s printed %d bytes that are not the page's %d", page, out.Len(), len(want))
		}
		for _, args := range [][]string{{"reference", page, "-o", ""}, {"reference", "-o", "", page}} {
			path := filepath.Join(t.TempDir(), page+".md")
			args[slicesIndex(args, "")] = path
			if err := run(args, &out, &errs); err != nil {
				t.Fatalf("%v: %v (%s)", args, err, errs.String())
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != want {
				t.Errorf("%v wrote %d bytes (%v), want the page's %d", args, len(body), err, len(want))
			}
		}
	}
}

// NAMING NO PAGE LISTS THEM, one to a line, which is how a script asks this build
// what it generates.
func TestReferenceAloneListsThePages(t *testing.T) {
	t.Parallel()
	var out, errs bytes.Buffer
	if err := run([]string{"reference"}, &out, &errs); err != nil {
		t.Fatalf("bare reference: %v (%s)", err, errs.String())
	}
	if want := strings.Join(reference.Pages(), "\n") + "\n"; out.String() != want {
		t.Errorf("bare reference printed %q, want %q", out.String(), want)
	}
}

func TestReferenceRefusesWhatItCannotPrint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"reference", "nonesuch"}, strings.Join(reference.Pages(), ", ")},
		{[]string{"reference", "alarms", "metrics"}, "at most one page"},
		{[]string{"reference", "-o", filepath.Join(t.TempDir(), "x.md")}, "-o needs a page"},
	} {
		var out, errs bytes.Buffer
		if err := run(tc.args, &out, &errs); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%v: %v, want a refusal saying %q", tc.args, err, tc.says)
		}
		if out.Len() != 0 {
			t.Errorf("%v printed %q on stdout beside its refusal", tc.args, out.String())
		}
	}
}
