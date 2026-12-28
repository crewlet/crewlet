package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/confluence"
)

// `crewlet confluence provision` — registering the inbound hooks.
//
// It writes to the instance's administration and to none of its pages. On Data Center
// it registers one signed hook; on Cloud one token-bearing hook per event,
// because Cloud signs nothing and names no event in what it delivers.

// confluenceProvisionReads is every variable `crewlet confluence provision`
// reads of the company: the instance and its org account, and the two values
// the hooks it registers authenticate with — each minted when it resolves
// empty, which is why a value the fleet holds has to reach it
// ([companyStore.resolver]). They are the names a running node is asked to
// reveal.
func confluenceProvisionReads(cfg *config.Confluence) []string {
	return fieldReads(cfg.URL, cfg.CloudID, cfg.SiteURL, cfg.Email, cfg.Token, cfg.WebhookSecret, cfg.WebhookToken)
}

func runConfluenceProvision(inv invocation, args []string, stdout, stderr io.Writer) error {
	companyPath, args := splitSubject(args)

	fs := flag.NewFlagSet("confluence provision", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sinks := addSinkFlags(fs)
	publicURL := fs.String("public-url", "",
		"this deployment's public base URL, for registering the hooks; "+
			"defaults to "+publicURLDefault)
	recreate := addFreshSwitch(fs, "recreate-webhooks",
		"delete and remake every hook to mint a fresh token or secret; this "+
			"invalidates the value every other deployment of this company holds")
	dryRun := fs.Bool("dry-run", false,
		"read and report, and register nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	companyPath, given := onePositional(fs, companyPath)
	if given != 1 {
		fmt.Fprintln(stderr,
			"usage: crewlet confluence provision <company.yaml> "+
				"[-secret-store|-env-file PATH|-print] [-public-url URL] "+
				"[-recreate-webhooks] [-dry-run] [-config PATH] [-api URL]")
		return errors.New("name exactly one company document")
	}

	company, err := config.LoadCompanyToRun(companyPath, nil)
	if err != nil {
		return err
	}
	cfg := company.Integrations.Confluence
	if cfg == nil {
		return errors.New(
			"confluence: the company config has no integrations.confluence " +
				"block, so there is no instance to reconcile")
	}

	// RESOLVED BEFORE ANYTHING IS PRINTED, a -dry-run's included, for the
	// reason Jira's command gives; the hooks' whole ${VAR}s, which a real
	// run's sink reads back before it mints, are in the reads already. A real
	// run's sink is chosen before that, for the same reason.
	if !*dryRun {
		if err = sinks.check(); err != nil {
			return err
		}
	}
	ctx := context.Background()
	companySecrets, err := openCompanyStore(inv.environ, sinks.store,
		"crewlet confluence provision")
	if err != nil {
		return err
	}
	defer companySecrets.Close()
	env, err := companySecrets.resolver(ctx, confluenceProvisionReads(cfg), stdout)
	if err != nil {
		return err
	}
	boot := companySecrets.boot
	// BOTH OF THE HOOKS' VALUES: which one the instance's hooks use — the
	// token on Cloud, the secret on Data Center — is the instance's answer,
	// which the run has not asked for yet.
	hookBase := webhookBase(*publicURL, boot)
	if !*dryRun {
		if err = sinks.refuseOutranked(ctx, companySecrets, "Confluence", unionReads(
			webhookMintsInto(cfg.WebhookSecret, recreate.value().Asked(), env.Value, hookBase),
			webhookMintsInto(cfg.WebhookToken, recreate.value().Asked(), env.Value, hookBase)),
			stdout); err != nil {
			return err
		}
	}

	base := cfg.ResolvedBaseURL(env.Value)
	if base == "" {
		return fmt.Errorf(
			"confluence: neither integrations.confluence.url (%q) nor cloud_id "+
				"(%q) resolved to anything", cfg.URL, cfg.CloudID)
	}
	token := strings.TrimSpace(env.Value(cfg.Token))
	if token == "" {
		return fmt.Errorf(
			"confluence: integrations.confluence.token (%q) resolved empty; the "+
				"org account is what this run reads the instance with", cfg.Token)
	}
	client, err := confluence.NewClient(confluence.ClientOptions{
		URL: base, Email: env.Value(cfg.Email), Token: token,
		Declared: company.Integrations.Atlassian.Declared(),
	})
	if err != nil {
		return err
	}

	// THE SINK IS OPENED FOR A REAL RUN ONLY, for the reason every sibling
	// states: a dry run registers nothing and has nothing to record.
	opts := confluence.Options{
		Client: client, Config: cfg, Value: env.Value, Recreate: recreate.value(),
	}
	if *dryRun {
		fmt.Fprintln(stdout,
			"-dry-run: reading the instance; no hook will be registered.")
	} else {
		opts.WebhookBase = hookBase
		opts.WebhookBaseKey = webhookBaseKey(boot)
		sink, openErr := sinks.open(ctx, companySecrets, stdout)
		if openErr != nil {
			return openErr
		}
		opts.Sink = sink
	}

	res, err := confluence.Reconcile(ctx, opts)
	if res != nil {
		printConfluenceHooks(stdout, res)
	}
	return err
}

// printConfluenceHooks renders what the run found.
func printConfluenceHooks(w io.Writer, res *confluence.Result) {
	fmt.Fprintf(w, "\n%s instance, org account %s.\n", string(res.Deployment), res.Account)
	if len(res.Hooks) > 0 {
		fmt.Fprintf(w, "\n%d hook(s):\n", len(res.Hooks))
		for _, hook := range res.Hooks {
			state := "converged"
			switch {
			case !hook.Hooked():
				// A REACHABLE BRANCH NOW. Every failure used to return
				// an error, so the reconcile never yielded a hook
				// without a URL and this printed nothing ever; a refused
				// event is recorded and the walk continues, so one
				// bad event no longer hides the other seven. orDash,
				// since an empty detail would render as a dangling
				// colon.
				state = "NOT registered: " + orDash(hook.Detail)
			case hook.Created:
				state = "created"
			}
			// THE TOKEN IS NOT PRINTED. The Cloud target carries it in the
			// query, and a run's stdout is the one place an operator pastes
			// into a ticket. The path is what tells them where it points.
			fmt.Fprintf(w, "  %-16s %s\n", hook.Event, redactQuery(hook.URL)+"  "+state)
		}
	}
	if len(res.Notes) > 0 {
		fmt.Fprintf(w, "\n%d note(s):\n", len(res.Notes))
		for _, note := range res.Notes {
			fmt.Fprintf(w, "  - %s\n", note)
		}
	}
}

// redactQuery drops a URL's query string, which on the Cloud route is the
// credential.
func redactQuery(raw string) string {
	if i := strings.Index(raw, "?"); i >= 0 {
		return raw[:i] + "?token=…"
	}
	return raw
}
