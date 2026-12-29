package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/try"
)

const moduleTryUsage = `crewlet module try DIR TOOL [-args JSON] [-answer FILE] [-set NAME=VALUE]...
crewlet module try DIR [PRODUCT] -delivery FILE [-account HANDLE=ID]... [-to HANDLE] [-set NAME=VALUE]...

Sends nothing and opens no store: it needs no node, no company and no key.
Shows what a module's file makes of one call of a tool, or of one delivery of
the app's. DIR is the module's folder, or its package file. PRODUCT is needed
where several of the module's products take deliveries.

  -args JSON          what the agent says, as an object
  -answer FILE        a recorded answer of the app's, as curl -i prints it, or its body alone
  -delivery FILE      a recorded delivery: its header lines, an empty line, its body
  -account HANDLE=ID  the account an agent has at the app; once for each agent, and
                      once more for the name that a mention has it by
  -to HANDLE          the agent whose own address the delivery came to
  -set NAME=VALUE     an answer of the form, such as company.plan=free. A secret is refused

It exits with 1 where the file, the arguments or the recording are refused.
`

// repeated is a flag that may stand there more than once.
type repeated []string

func (r *repeated) String() string { return strings.Join(*r, " ") }
func (r *repeated) Set(v string) error {
	*r = append(*r, v)
	return nil
}

// moduleTry shows what a node would make of one call or one delivery ([try]). NO CONFIG AND
// NO ENVIRONMENT REACH IT, so that it has no key to send with and no node to ask.
func moduleTry(args []string, stdout, stderr io.Writer) error {
	dir, args := splitSubject(args)
	name, args := splitSubject(args) // a tool's, or with -delivery a product's
	fs := flag.NewFlagSet("module try", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, moduleTryUsage) }
	said := fs.String("args", "", "")
	answer := fs.String("answer", "", "")
	delivery := fs.String("delivery", "", "")
	to := fs.String("to", "", "")
	var accounts, set repeated
	fs.Var(&accounts, "account", "")
	fs.Var(&set, "set", "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ofCall, ofDelivery := *said != "" || *answer != "", *to != "" || len(accounts) > 0
	switch {
	case dir == "" || fs.NArg() > 0:
		return errors.New("name the module's folder, then one tool or -delivery FILE, then the flags")
	case name == "" && *delivery == "":
		return errors.New("name one tool to call, or a recorded delivery with -delivery FILE")
	case *delivery == "" && ofDelivery:
		return errors.New("-account and -to are for a delivery, and a call of a tool has neither")
	case *delivery != "" && ofCall:
		return errors.New("-args and -answer are for a call of a tool, and a delivery has neither")
	}
	d, err := looked(dir)
	if err != nil {
		return err
	}
	// WHOLE OR NOTHING, so that a refusal never stands under half of what it refuses.
	var out bytes.Buffer
	if *delivery != "" {
		var raw []byte
		if raw, err = os.ReadFile(*delivery); err == nil {
			err = try.Delivery{Raw: raw, Of: name, Accounts: accounts, To: *to, Set: set}.Show(context.Background(), &out, d)
		}
	} else {
		c := try.Call{Tool: name, Set: set}
		if *said != "" {
			if err = json.Unmarshal([]byte(*said), &c.Args); err != nil {
				return fmt.Errorf(`-args is no JSON object, such as {"id": "t-81"}: %w`, err)
			}
		}
		if *answer != "" {
			if c.Answer, err = os.ReadFile(*answer); err != nil {
				return err
			}
		}
		err = c.Show(context.Background(), &out, d)
	}
	if err != nil {
		return err
	}
	_, err = out.WriteTo(stdout)
	return err
}

// looked is the module of a folder that may lack its logo and its program still, or of a
// package file.
func looked(from string) (*module.Definition, error) {
	info, err := os.Stat(from)
	if err != nil {
		return nil, err
	}
	var d *module.Definition
	if info.IsDir() {
		d, err = pack.Look(os.DirFS(from))
	} else {
		var archive []byte
		if archive, err = os.ReadFile(from); err == nil {
			d, _, err = pack.Open(archive)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", from, err)
	}
	return d, nil
}
