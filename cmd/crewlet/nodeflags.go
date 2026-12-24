package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
)

// nodeFlags is the command line of `crewlet run`, which its engine and what stands in for
// that one are started with too.
type nodeFlags struct {
	set                          *flag.FlagSet
	cfg                          configFlags
	logLevel, logFormat, logFile *string
	debug                        *bool
	roles, mode, apiHost         *string
	apiPort                      *int
	importCompany, devPrincipal  *string
}

// parseNodeFlags reads args, and names command in what it prints of them.
func parseNodeFlags(command string, args []string, stderr io.Writer) (*nodeFlags, error) {
	file, args := splitSubject(args)
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	f := &nodeFlags{set: fs, cfg: addConfigFlags(fs)}
	f.logLevel = fs.String("log-level", "info", "log level: debug, info, warn, error")
	f.logFormat = fs.String("log-format", "console",
		"log format: console (columns and colour for a person), text or json")
	f.debug = fs.Bool("debug", false, "shorthand for -log-level debug")
	f.logFile = fs.String("log-file", "",
		"also write the log to this file, overriding logging.file.path; "+
			"an empty value writes no file")
	f.roles = fs.String("roles", "",
		"what this node runs, overriding node.roles: ingress, seats, workers")
	f.mode = fs.String("mode", string(statelog.ModeNormal),
		"normal (default), maintenance or seal. The two maintenance modes start "+
			"this node's broker and NO publisher, for a stream capacity change; "+
			"every node of the fleet has to be in the same one. See "+
			"`crewlet retention set-capacity`")
	f.apiHost = fs.String("api-host", "", "bind address, overriding api.host")
	f.apiPort = fs.Int("api-port", -1,
		"bind port, overriding api.port; 0 serves no HTTP at all")
	// On run's own set, not addConfigFlags: `validate` has nothing to
	// override, and a flag that parses and means nothing is a defect.
	f.importCompany = fs.String(importCompanyFlag, "",
		"Tier B config to make the active revision NOW, over whatever the "+
			"fleet is running; -company only bootstraps a company that does "+
			"not exist yet")
	// A flag, never a config field: a field reaches production by being
	// copied into an image. See auth.NewDevPrincipal for the two refusals.
	f.devPrincipal = fs.String("dev-principal", "",
		"Development only: treat every request without a token as this "+
			"login, with every app (and admin when api.auth.admin is "+
			"serve). Only works on a development build bound to loopback")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	// The positional is the Tier A path, and a leftover is refused: flag
	// parsing stops at the first non-flag token, so `crewlet run
	// /etc/crewlet.yaml -debug` would discard the path and boot from
	// ./crewlet.yaml without mentioning it.
	file, given := onePositional(fs, file)
	if given > 1 {
		// Every flag run registers bar -config (the positional, whose second
		// naming is the error): the only synopsis an operator sees on wrong
		// arguments, and a flag missing from it is one they do not reach for.
		fmt.Fprintln(stderr, "usage: crewlet", command, "[<config.yaml>] "+
			"[-company <company.yaml> | -import-company <company.yaml>] "+
			"[-log-level …] [-log-format …] [-log-file …] [-debug] "+
			"[-roles …] [-mode …] [-api-host …] [-api-port …] "+
			"[-dev-principal …]")
		return nil, errors.New("name at most one config document")
	}
	if file != "" {
		if isFlagSet(fs, "config") {
			return nil, errors.New(
				"the config document is named twice, as a positional argument " +
					"and as -config; they would have to agree and nothing " +
					"checks that they do")
		}
		*f.cfg.bootstrap = file
	}
	return f, nil
}

// logAsFlagged has this process log as the flags alone say: reading the file is what
// `-debug` is most often turned on to watch. The writer is not a command's to install
// (see [run]).
func (f *nodeFlags) logAsFlagged(log *slog.Logger) {
	logging.SetVerbosity(flagLogLevel(*f.logLevel, *f.debug), logging.ParseFormat(*f.logFormat))
	warnUnrecognisedLogNames(log, "flag", "-log-level", *f.logLevel, "-log-format", *f.logFormat)
}

// logAsConfigured has it log as boot says from here on, the flags over it, and to the file
// that names. detach closes the file, and is never nil.
//
// THE FLAGS FOLD INTO THE DOCUMENT, as -roles and the API flags do ([nodeFlags.fold]), so
// everything reading Tier A's `logging:` block reads what this run applies (the advisory
// about a verbose broker included, which `-debug` would otherwise trip).
func (f *nodeFlags) logAsConfigured(boot *config.Bootstrap) (detach func(), err error) {
	if err = overrideLogging(boot, f.set, *f.logLevel, *f.logFormat, *f.debug, *f.logFile); err != nil {
		return func() {}, err
	}
	logging.SetVerbosity(boot.LogSettings())
	settings, _ := boot.Logging.File.LogFileSettings()
	detach, err = attachLogFile(settings, boot.Logging.StderrEnabled(), os.Stderr)
	if err != nil {
		return func() {}, err
	}
	return detach, nil
}

// fold puts the node's flags over boot and judges what comes of it.
//
// AFTER THE FILE LOADED, so a validation failure names the file's value, and each only
// where it was given: an unset -api-port is not "port 0", which serves no HTTP and deafens
// every integration. Then every other Tier A rule, over the folded document
// ([validateFolded] says why the engine's own check is too late).
func (f *nodeFlags) fold(boot *config.Bootstrap) error {
	if err := overrideNode(boot, f.set, *f.roles, *f.apiHost, *f.apiPort); err != nil {
		return err
	}
	return validateFolded(boot, f.set)
}

// importCompanyFlag names the flag that makes a file the company, once.
const importCompanyFlag = "import-company"

// startedAgain is what the engine after this one is started with: what this one was, less
// the company it was told to import, once it has. The flag says NOW: given again by a
// restart, weeks later, it would put that company back over all the company has become.
func (f *nodeFlags) startedAgain(imported bool) []string {
	args := []string{"-config=" + *f.cfg.bootstrap}
	f.set.Visit(func(given *flag.Flag) {
		if given.Name == "config" || imported && given.Name == importCompanyFlag {
			return
		}
		args = append(args, "-"+given.Name+"="+given.Value.String())
	})
	return args
}
