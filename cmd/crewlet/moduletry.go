package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	modulehost "github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/try"
)

const moduleTryUsage = `crewlet module try DIR TOOL [-args JSON] [-answer FILE | -answers DIR] [-set NAME=VALUE]...
crewlet module try DIR [PRODUCT] -delivery FILE [-answers DIR] [-account HANDLE=ID]... [-to HANDLE] [-set NAME=VALUE]...

Sends nothing and opens no store: it needs no node, no company and no key.
Shows what a module's file makes of one call of a tool, or of one delivery of
the app's. DIR is the module's folder, or its package file. PRODUCT is needed
where several of the module's products take deliveries.

  -args JSON          what the agent says, as an object
  -answer FILE        a recorded answer of the app's, as curl -i prints it, or its body alone
  -answers DIR        for what the module's program answers, which runs then: a folder with a
                      file for each request it makes of the app, whose first line is the
                      request, such as GET https://api.example.com/v1/me, with * for any
                      text, and under it the answer as -answer has it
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
	flags := flag.NewFlagSet("module try", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, moduleTryUsage) }
	said := flags.String("args", "", "")
	answer := flags.String("answer", "", "")
	answers := flags.String("answers", "", "")
	delivery := flags.String("delivery", "", "")
	to := flags.String("to", "", "")
	var accounts, set repeated
	flags.Var(&accounts, "account", "")
	flags.Var(&set, "set", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	ofCall, ofDelivery := *said != "" || *answer != "", *to != "" || len(accounts) > 0
	switch {
	case dir == "" || flags.NArg() > 0:
		return errors.New("name the module's folder, then one tool or -delivery FILE, then the flags")
	case name == "" && *delivery == "":
		return errors.New("name one tool to call, or a recorded delivery with -delivery FILE")
	case *delivery == "" && ofDelivery:
		return errors.New("-account and -to are for a delivery, and a call of a tool has neither")
	case *delivery != "" && ofCall:
		return errors.New("-args and -answer are for a call of a tool, and a delivery has neither")
	}
	d, bytecode, err := looked(dir)
	if err != nil {
		return err
	}
	var program *try.Program
	if *answers != "" {
		var done func()
		if program, done, err = programTry(d, bytecode, *answers); err != nil {
			return err
		}
		defer done()
	}
	// WHOLE OR NOTHING, so that a refusal never stands under half of what it refuses.
	var out bytes.Buffer
	if *delivery != "" {
		var raw []byte
		if raw, err = os.ReadFile(*delivery); err == nil {
			err = try.Delivery{Raw: raw, Of: name, Accounts: accounts, To: *to, Set: set, Program: program}.Show(context.Background(), &out, d)
		}
	} else {
		c := try.Call{Tool: name, Set: set, Program: program}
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

// programTry is d's program, which runs in a folder of this command's own that done removes,
// with the answers recorded in the folder called from.
func programTry(d *module.Definition, bytecode []byte, from string) (p *try.Program, done func(), err error) {
	switch {
	case d.Program == nil:
		return nil, nil, fmt.Errorf("-answers: %s brings no program that would ask for them", d.Title)
	case bytecode == nil:
		return nil, nil, fmt.Errorf("the module has a program, and its folder holds no %s: build it first", pack.Program)
	}
	files, err := os.ReadDir(from)
	if err != nil {
		return nil, nil, fmt.Errorf("-answers: %w", err)
	}
	p = &try.Program{Program: modulehost.Program{Module: d.Name, SHA256: fmt.Sprintf("%x", sha256.Sum256(bytecode)), Protocol: d.Program.Protocol,
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bytecode)), nil }}}
	for _, f := range files {
		if f.IsDir() || strings.HasPrefix(f.Name(), ".") {
			continue
		}
		var raw []byte
		if raw, err = os.ReadFile(filepath.Join(from, f.Name())); err != nil {
			return nil, nil, fmt.Errorf("-answers: %w", err)
		}
		p.Answers = append(p.Answers, try.Answer{Name: f.Name(), Raw: raw})
	}
	runner, done, err := compiler()
	if err != nil {
		return nil, nil, err
	}
	p.Runner = runner
	return p, done, nil
}

// looked is the module of a folder that may lack its logo and its program still, or of a
// package file, and its program where that is there.
func looked(from string) (d *module.Definition, program []byte, err error) {
	info, err := os.Stat(from)
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		if d, err = pack.Look(os.DirFS(from)); err == nil && d.Program != nil {
			if program, err = os.ReadFile(filepath.Join(from, pack.Program)); errors.Is(err, fs.ErrNotExist) {
				program, err = nil, nil
			}
		}
	} else {
		var archive []byte
		var files pack.Files
		if archive, err = os.ReadFile(from); err == nil {
			d, files, err = pack.Open(archive)
			program = files.Program
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", from, err)
	}
	return d, program, nil
}
