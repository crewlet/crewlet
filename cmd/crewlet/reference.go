package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/crewlet/crewlet/internal/reference"
)

// emitReference prints the generated part of a reference page, or lists the
// pages. The docs site's build runs it in this version's own image to fill in the
// markers docs/reference/ commits (internal/reference), with no network and no
// writable file, so it reads the build alone.
func emitReference(args []string, stdout, stderr io.Writer) error {
	// The page comes off the front before flags parse, as emitSchema's tier does.
	page, args := splitSubject(args)
	fs := flag.NewFlagSet("reference", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("o", "", "write to this file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	page, given := onePositional(fs, page)
	if given > 1 {
		fmt.Fprintf(stderr, "usage: crewlet reference [%s] [-o path]\n",
			strings.Join(reference.Pages(), "|"))
		return errors.New("name at most one page")
	}
	if page == "" {
		if *out != "" {
			return fmt.Errorf("-o needs a page to write: %s", strings.Join(reference.Pages(), ", "))
		}
		_, err := fmt.Fprintln(stdout, strings.Join(reference.Pages(), "\n"))
		return err
	}
	text, err := reference.Render(page)
	if err != nil {
		return err
	}
	if *out == "" {
		_, err := io.WriteString(stdout, text)
		return err
	}
	if err := os.WriteFile(*out, []byte(text), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}
	fmt.Fprintf(stdout, "wrote %s (%s, %d bytes)\n", *out, page, len(text))
	return nil
}
