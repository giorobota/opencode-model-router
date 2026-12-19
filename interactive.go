package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func printInteractiveHelp(output io.Writer) {
	fmt.Fprintf(output, "\n%s\n", consoleStyle(output, "1;36", "Plan and run"))
	fmt.Fprintln(output, `  Type a request or /plan REQUEST   Create a tracked plan
  /build REQUEST                    Implement and verify in this project
  /status                           Show task readiness and open questions
  /run TASK [RUNNER] [MODEL]         Run a ready task
  /run-all [RUNNER] [MODEL]          Run all unfinished tasks in order
  /answer ID RESPONSE               Save an optional clarification
  /handoff TASK                     Show a Markdown brief
  /use PATH                         Open another tracker`)
	fmt.Fprintf(output, "\n%s\n", consoleStyle(output, "1;36", "Open Design"))
	fmt.Fprintln(output, `  /site                            Check the local Open Design connection
  /site design BRIEF               Generate a site
  /site publish PROJECT [PROVIDER] Deploy an existing site
  /site launch BRIEF               Generate and deploy a site`)
	fmt.Fprintf(output, "\n%s\n", consoleStyle(output, "1;36", "Settings and help"))
	fmt.Fprintln(output, `  /providers [LIST]                 Show or choose OpenCode providers
  /review [on|off]                  Review prompts with a model (default on)
  /questions [on|off]               Suggest optional questions (default off)
  /help                             Show commands
  /exit                             Leave the router`)
}

func openInteractive(ctx context.Context, input io.Reader, output, diagnostics io.Writer) error {
	project, err := os.Getwd()
	if err != nil {
		return err
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	key := sha256.Sum256([]byte(project))
	store := filepath.Join(config, "opencode-router", "projects", fmt.Sprintf("%x", key[:]))
	return interactive(ctx, project, store, input, output, diagnostics)
}

func savedTrackerPaths(store string) ([]string, error) {
	entries, err := os.ReadDir(store)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "plan-") && strings.HasSuffix(entry.Name(), ".json") {
			paths = append(paths, filepath.Join(store, entry.Name()))
		}
	}
	return paths, nil
}

func latestTracker(project, store string) (string, error) {
	paths, err := savedTrackerPaths(store)
	if err != nil {
		return "", err
	}
	paths = append([]string{filepath.Join(project, defaultTracker)}, paths...)
	var active string
	var newest time.Time
	for _, path := range paths {
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && (active == "" || info.ModTime().After(newest)) {
			active, newest = path, info.ModTime()
		}
	}
	return active, nil
}

func interactive(ctx context.Context, project, store string, input io.Reader, output, diagnostics io.Writer) error {
	active, err := latestTracker(project, store)
	if err != nil {
		return err
	}

	fmt.Fprintf(output, "%s\n  Project: %s\n", consoleStyle(output, "1;36", "OpenCode Model Router"), project)
	if active != "" {
		fmt.Fprintf(output, "  Active tracker: %s\n", active)
	}
	fmt.Fprintln(output, "\nUse /build REQUEST to build an app here · /plan REQUEST to plan · /help for commands")
	fmt.Fprintln(output, "AI review on · Optional questions off")

	type entry struct {
		line string
		err  error
	}
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan entry)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 4096), 4<<20)
		for scanner.Scan() {
			select {
			case lines <- entry{line: scanner.Text()}:
			case <-readCtx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- entry{err: err}:
			case <-readCtx.Done():
			}
		}
	}()

	providers := ""
	followUps := false
	aiReview := true
	for {
		fmt.Fprintf(output, "\n%s ", consoleStyle(output, "1;36", "router>"))
		select {
		case <-ctx.Done():
			return nil
		case next, ok := <-lines:
			if !ok {
				fmt.Fprintln(output)
				return nil
			}
			if next.err != nil {
				return next.err
			}
			line := strings.TrimSpace(next.line)
			if line == "" {
				continue
			}

			command := strings.Fields(line)[0]
			value := strings.TrimSpace(strings.TrimPrefix(line, command))
			var args []string
			switch command {
			case "/exit", "/quit":
				return nil
			case "/help":
				printInteractiveHelp(output)
				continue
			case "/site":
				args, err := interactiveSiteArgs(value)
				if err == nil {
					err = dispatch(ctx, args, strings.NewReader(""), output, diagnostics)
				}
				if err != nil {
					fmt.Fprintln(diagnostics, "router:", err)
				}
				continue
			case "/use":
				path := value
				if !filepath.IsAbs(path) {
					path = filepath.Join(project, path)
				}
				if _, err := readTracker(path); err != nil {
					fmt.Fprintln(diagnostics, "router:", err)
				} else {
					active = path
					fmt.Fprintf(output, "Active tracker: %s\n", active)
				}
				continue
			case "/questions", "/review":
				setting, description := &followUps, "Follow-up questions are"
				if command == "/review" {
					setting, description = &aiReview, "AI prompt review is"
				}
				switch value {
				case "on":
					*setting = true
				case "off":
					*setting = false
				case "":
				default:
					fmt.Fprintf(diagnostics, "router: use %s on or %s off\n", command, command)
					continue
				}
				state := "off"
				if *setting {
					state = "on"
				}
				fmt.Fprintf(output, "%s %s for new plans.\n", description, state)
				continue
			case "/providers":
				if value == "" {
					configured, _ := providerList(providers)
					fmt.Fprintf(output, "OpenCode providers for new plans: %s\n", strings.Join(configured, ","))
					continue
				}
				configured, err := providerList(value)
				if err != nil {
					fmt.Fprintln(diagnostics, "router:", err)
				} else {
					providers = strings.Join(configured, ",")
					fmt.Fprintf(output, "OpenCode providers for new plans: %s\n", providers)
				}
				continue
			case "/status", "/run", "/run-all", "/answer", "/handoff":
				if active == "" {
					fmt.Fprintln(diagnostics, "router: type a request to create a tracked plan first")
					continue
				}
				switch command {
				case "/status":
					args = []string{"status", "--track", active}
				case "/run", "/run-all":
					fields := strings.Fields(value)
					action, usage := []string{"run-all"}, "/run-all [RUNNER] [MODEL]"
					if command == "/run" {
						if len(fields) == 0 {
							fmt.Fprintln(diagnostics, "router: use /run TASK [RUNNER] [MODEL]")
							continue
						}
						action, usage = []string{"run", fields[0]}, "/run TASK [RUNNER] [MODEL]"
						fields = fields[1:]
					}
					if len(fields) > 2 {
						fmt.Fprintln(diagnostics, "router: use", usage)
						continue
					}
					args = []string{"task", "--track", active}
					if len(fields) >= 1 {
						args = append(args, "--via", fields[0])
					}
					if len(fields) == 2 {
						args = append(args, "--native-model", fields[1])
					}
					args = append(args, action...)
				case "/handoff":
					args = []string{"handoff", "--track", active, value}
				case "/answer":
					id := ""
					if fields := strings.Fields(value); len(fields) != 0 {
						id = fields[0]
					}
					answer := strings.TrimSpace(strings.TrimPrefix(value, id))
					args = []string{"answer", "--track", active, id, answer}
				}
			default:
				build := command == "/build"
				if build || command == "/plan" {
					if value == "" {
						fmt.Fprintf(diagnostics, "router: use %s REQUEST\n", command)
						continue
					}
					line = value
				} else if strings.HasPrefix(command, "/") {
					fmt.Fprintf(diagnostics, "router: unknown command %s; use /help\n", command)
					continue
				}
				path := filepath.Join(store, "plan-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".json")
				args = []string{"plan", "--dir", project, "--track", path}
				if build {
					args = append(args, "--implementation")
					line += "\n\nBuild the runnable app in this workspace. Verify it and report the exact command to start it."
				}
				if aiReview {
					args = append(args, "--review")
				}
				if providers != "" {
					args = append(args, "--providers", providers)
				}
				if followUps {
					args = append(args, "--questions")
				}
				args = append(args, "--", line)
				planErr := dispatch(ctx, args, input, output, diagnostics)
				if _, err := os.Stat(path); err == nil {
					active = path
					if build && planErr == nil {
						planErr = dispatch(ctx, []string{"task", "--track", active, "run-all"}, input, output, diagnostics)
					} else if !build {
						fmt.Fprintf(output, "\n%s /status · /run TASK · /run-all · /handoff TASK\n", consoleStyle(output, "1;32", "Next:"))
					}
				}
				if planErr != nil {
					fmt.Fprintln(diagnostics, "router:", planErr)
				}
				continue
			}
			if err := dispatch(ctx, args, input, output, diagnostics); err != nil {
				fmt.Fprintln(diagnostics, "router:", err)
			}
		}
	}
}

func interactiveSiteArgs(value string) ([]string, error) {
	fields := strings.Fields(value)
	if len(fields) == 0 || value == "status" {
		return []string{"site", "status"}, nil
	}
	switch fields[0] {
	case "design", "launch":
		args := []string{"site", "design"}
		if fields[0] == "launch" {
			args = append(args, "--publish")
		}
		return append(args, "--", strings.TrimSpace(strings.TrimPrefix(value, fields[0]))), nil
	case "publish":
		if len(fields) == 2 {
			return []string{"site", "publish", "--", fields[1]}, nil
		}
		if len(fields) == 3 {
			return []string{"site", "publish", "--provider=" + fields[2], "--", fields[1]}, nil
		}
	}
	return nil, errors.New("use /site design BRIEF, /site launch BRIEF, or /site publish PROJECT [PROVIDER]")
}
