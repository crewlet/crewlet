package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// retentionAdoptSnapshot is `crewlet retention adopt-snapshot`: a node goes back to its own snapshot, where that holds
// what its rows and a log lost ([engine.Engine.AdoptOwnSnapshot]).
//
// A VERB OF ITS OWN BESIDE reanchor, which comes after it: this one gives nothing up, and only over the rows it puts
// back can the other say what is left to give up.
func retentionAdoptSnapshot(environ config.Source, args []string, stdout, stderr io.Writer) error {
	var stream, confirm *string
	client, err := nodeClientFor(environ, args, "retention adopt-snapshot", stderr, func(fs *flag.FlagSet) {
		stream = fs.String("stream", "", "the log this node asks about; required")
		confirm = fs.String("confirm", "", "the live stream's own created_at, which this verb prints when it is omitted")
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(*stream) == "" {
		fmt.Fprintln(stderr, "usage: crewlet retention adopt-snapshot -stream <name> -confirm <the live stream's created_at>")
		return errors.New("name the log")
	}
	return adoptSnapshot(context.Background(), client, *stream, strings.TrimSpace(*confirm), stdout)
}

// adoptSnapshot asks client's node what it would go back to for stream, and once confirmed has it go back.
func adoptSnapshot(ctx context.Context, client *nodeClient, stream, confirm string, stdout io.Writer) error {
	path := "/worklet/retention/adopt-snapshot?stream=" + url.QueryEscape(stream)
	client = client.patiently(reanchorRequestTimeout) // a copy of the whole database
	var answer struct {
		CreatedAt time.Time          `json:"created_at"`
		Snapshot  engine.OwnSnapshot `json:"own_snapshot"`
	}
	if confirm == "" {
		if err := client.get(ctx, path, &answer); err != nil {
			return adoptRefused(client, err)
		}
		own := answer.Snapshot
		fmt.Fprintf(stdout, "This node's snapshot of %s reads %s up to %s, which neither its rows nor the log hold now.\n\n"+
			"It is put back WHOLE, over the rows of every log. Nothing is given up by that, and the snapshot stays.\n",
			own.TakenAt.UTC().Format(time.RFC3339), stream, own.Read)
		for _, log := range own.Again {
			fmt.Fprintf(stdout, "%s goes back to record %d and is read again up to %d, which its log still holds.\n",
				log.Stream, log.After, log.To)
		}
		if len(own.Decide) > 0 {
			fmt.Fprintf(stdout, "This node answers nothing from %s until that is re-anchored.\n", words.And(own.Decide))
		}
		fmt.Fprintf(stdout, "\nRe-run with:\n  crewlet retention adopt-snapshot -stream %s -confirm %s\n", stream,
			statelog.ConfirmationOf(answer.CreatedAt))
		return errors.New("confirm the stream's own created_at")
	}
	if err := client.post(ctx, path+"&confirm="+url.QueryEscape(confirm), &answer); err != nil {
		return adoptRefused(client, err)
	}
	own := answer.Snapshot
	fmt.Fprintf(stdout, "This node's rows are those of its snapshot of %s again, which reads %s up to %s.\n\n"+
		"NOTHING IS RE-ANCHORED YET, and until it is this node answers nothing from what follows. Each says what it would "+
		"give up before it does:\n", own.TakenAt.UTC().Format(time.RFC3339), stream, own.Read)
	for _, log := range own.Decide {
		fmt.Fprintf(stdout, "  crewlet retention reanchor -stream %s\n", log)
	}
	return nil
}

// adoptRefused is a refusal in an operator's words: a node that doesn't know the route is one of an older build, or one
// that serves no more than its probes.
func adoptRefused(client *nodeClient, err error) error {
	var refusal *nodeRefusal
	if errors.As(err, &refusal) && refusal.Code == string(httpjson.CodeNoRoute) {
		return fmt.Errorf("%s doesn't know `adopt-snapshot`, and nothing was changed: it runs an older build, or has no %s "+
			"role. Upgrade it, or point -api at a node with that role", client.base, placement.RoleIngress)
	}
	return err
}
