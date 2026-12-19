package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func siteCommand(ctx context.Context, args []string, input io.Reader, output, diagnostics io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(output, "Usage: opencode-router site <status|design|publish> [flags]\n\nstatus   Check local Open Design and publishing providers\ndesign   Generate a site from a brief, with optional --publish\npublish  Deploy the HTML entry from an existing Open Design project\n\nUse site <command> --help for options.")
		return nil
	}
	command := args[0]
	flags := flag.NewFlagSet("site "+command, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	daemon := flags.String("daemon-url", "", "local Open Design URL (defaults to desktop discovery or port 7456)")
	timeout := flags.Duration("timeout", 10*time.Minute, "time limit for the site operation")
	var name, agent, modelID, briefFile, provider, entry string
	var publish bool
	var usage string
	switch command {
	case "status":
		usage = "status [flags]"
	case "design":
		usage = "design [flags] BRIEF"
		flags.StringVar(&name, "name", "Router site", "name for the new Open Design project")
		flags.StringVar(&agent, "agent", "", "Open Design agent ID (defaults to the app's configured agent)")
		flags.StringVar(&modelID, "model", "", "model ID or alias for the Open Design agent")
		flags.StringVar(&briefFile, "prompt-file", "", "read the site brief from a file or - for stdin")
		flags.BoolVar(&publish, "publish", false, "deploy the finished site")
	case "publish":
		usage = "publish [flags] PROJECT_ID"
		flags.StringVar(&entry, "file", "index.html", "HTML entry relative to the Open Design project")
	default:
		return fmt.Errorf("unknown site command %q (use site --help)", command)
	}
	if command != "status" {
		flags.StringVar(&provider, "provider", "", "publishing provider: vercel or cloudflare-pages (defaults to the first configured provider)")
	}
	flags.Usage = func() {
		fmt.Fprintf(diagnostics, "Usage: opencode-router site %s\n", usage)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *timeout <= 0 {
		return errors.New("site timeout must be positive")
	}
	if provider == "vercel" {
		provider = "vercel-self"
	}
	if provider != "" && provider != "vercel-self" && provider != "cloudflare-pages" {
		return errors.New("provider must be vercel or cloudflare-pages")
	}
	var brief string
	switch command {
	case "status":
		if flags.NArg() != 0 {
			return errors.New("site status takes flags only")
		}
	case "design":
		if strings.TrimSpace(name) == "" || len(name) > 200 {
			return errors.New("project name must contain text and be at most 200 bytes")
		}
		if agent != "" && !validDesignID(agent) {
			return errors.New("provide a valid Open Design agent ID")
		}
		if provider != "" && !publish {
			return errors.New("--provider requires --publish when designing a site")
		}
		var err error
		brief, err = getPrompt(briefFile, flags.Args(), input)
		if err != nil {
			return err
		}
	case "publish":
		if flags.NArg() != 1 || !validDesignID(flags.Arg(0)) || !validSiteEntry(entry) {
			return errors.New("provide an Open Design project ID and a project-relative .html entry")
		}
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	design, err := connectOpenDesign(ctx, *daemon)
	if err != nil {
		return err
	}
	defer design.client.CloseIdleConnections()
	if command == "status" {
		return printSiteStatus(ctx, design, output)
	}
	if publish || command == "publish" {
		provider, err = design.deployProvider(ctx, provider)
		if err != nil {
			return err
		}
	}
	if command == "publish" {
		return design.publishSite(ctx, flags.Arg(0), entry, provider, output)
	}
	id, err := design.buildSite(ctx, strings.TrimSpace(name), agent, modelID, brief, diagnostics)
	if err != nil {
		return err
	}
	fmt.Fprintf(output, "%s Project %s\n  Preview: %s/api/projects/%s/files/index.html\n",
		consoleStyle(output, "1;32", "[SITE READY]"), id, design.base, id)
	if publish {
		return design.publishSite(ctx, id, "index.html", provider, output)
	}
	return nil
}

func printSiteStatus(ctx context.Context, design openDesign, output io.Writer) error {
	var health struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if err := design.request(ctx, http.MethodGet, "/api/health", nil, &health); err != nil {
		return err
	}
	if !health.OK || health.Version == "" {
		return errors.New("the local endpoint did not report an Open Design version")
	}
	fmt.Fprintf(output, "%s %s · %s\n", consoleStyle(output, "1;36", "Open Design"), health.Version, design.base)
	for _, provider := range designProviders {
		configured, err := design.configured(ctx, provider)
		if err != nil {
			return err
		}
		state := "setup needed"
		if configured {
			state = "configured"
		}
		fmt.Fprintf(output, "  %s: %s\n", provider, state)
	}
	return nil
}
