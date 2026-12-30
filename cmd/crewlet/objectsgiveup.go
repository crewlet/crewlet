package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/shellword"
)

// `crewlet objects give-up`: the company's files go on without an object store that is gone for good, one that they are on their way out of
// (internal/engine/filesgiveup.go). Any node that runs takes it.
//
// WITHOUT -confirm IT IS ONLY LOOKED AT: what becomes of the files is said, and nothing is done.

// objectsGiveUpUsage is the command's usage.
const objectsGiveUpUsage = "crewlet objects give-up <store> [<config.yaml>] [-confirm <store>] [-api URL]"

// errUnnamedStore is `objects give-up` without a store, once those there are were named.
var errUnnamedStore = errors.New("name the one that is gone for good")

// objectsGiveUp is `crewlet objects give-up`.
func objectsGiveUp(environ config.Source, args []string, stdout, stderr io.Writer) error {
	store, rest := splitSubject(args)
	var confirm string
	client, err := nodeClientFor(environ, rest, "objects give-up", stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&confirm, "confirm", "", "repeat the store to have the files go on without it; without it, only what that comes to is said")
	})
	switch {
	case err != nil:
		return err
	case store == "":
		fmt.Fprintln(stderr, "usage: "+objectsGiveUpUsage)
		return storesLeft(client, stdout)
	case confirm != "" && confirm != store:
		return fmt.Errorf("-confirm names %s, and the store to give up is %s", confirm, store)
	}
	query := url.Values{"store": {store}, "confirm": {store}}
	if confirm == "" {
		query.Set("dry_run", "true")
	}
	var says struct {
		Again bool   `json:"again"`
		Files string `json:"files"`
	}
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).post(context.Background(), "/objects/give-up?"+query.Encode(), &says)
	var lost noAnswer
	switch {
	case errors.As(err, &lost) && confirm != "":
		fmt.Fprintln(stderr, "No answer came, so whether it was given up is unknown. `crewlet fleet settings` says, and asking again is safe.")
		return err
	case err != nil:
		return err
	case says.Again:
		fmt.Fprintf(stdout, "%s was given up already. %s\n", store, says.Files)
		return nil
	case confirm == "":
		fmt.Fprintln(stdout, says.Files)
		return fmt.Errorf("nothing was done yet: run this again with -confirm %s", shellword.Word(store))
	}
	fmt.Fprintf(stdout, "The company's files go on without %s. %s\n`crewlet fleet settings` says how far they are.\n", store, says.Files)
	return nil
}

// storesLeft names the stores that the company's files are on their way out of, each as a shell takes it, and is always an error: nobody said which.
func storesLeft(client *nodeClient, stdout io.Writer) error {
	var view fleetWideView
	if err := client.get(context.Background(), "/fleet/settings?class=fleet", &view); err != nil {
		return err
	}
	switch files := view.Files; {
	case files == nil || files.In == "":
		return errors.New("where the company's files are can't be told now: ask again in a moment")
	case len(files.Also) == 0:
		return errors.New("there is no store to give up: the company's files are all in " + backendName(files.In))
	default:
		fmt.Fprintln(stdout, "The company's files are on their way out of:")
		for _, store := range files.Also {
			said := ""
			if slices.Contains(files.GivenUp, store) {
				said = " (given up already)"
			}
			fmt.Fprintf(stdout, "  %s%s\n", shellword.Word(store), said)
		}
		return errUnnamedStore
	}
}
