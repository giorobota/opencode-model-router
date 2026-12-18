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

const interactiveHelp = `Type a request to create a tracked plan.
/status             Show the active plan and open questions
/run TASK [RUNNER] [MODEL]   Run a task with OpenCode, Codex, or Claude Code
/providers LIST             Choose connected OpenCode providers for new plans
/handoff TASK               Show a Markdown brief for another agent
/answer ID RESPONSE Save a clarification for future tasks
/use PATH           Open another tracker
/help               Show these commands
/exit               Leave the router`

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

func latestTracker(project, store string) (string, error) {
	entries, err := os.ReadDir(store)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	paths := []string{filepath.Join(project, defaultTracker)}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "plan-") && strings.HasSuffix(entry.Name(), ".json") {
			paths = append(paths, filepath.Join(store, entry.Name()))
		}
	}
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

	fmt.Fprintf(output, "OpenCode Model Router · %s\n%s\n", project, interactiveHelp)
	if active != "" {
		fmt.Fprintf(output, "Active tracker: %s\n", active)
	}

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
	for {
		fmt.Fprint(output, "\nrouter> ")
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
				fmt.Fprintln(output, interactiveHelp)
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
			case "/providers":
				configured, err := providerList(value)
				if err != nil {
					fmt.Fprintln(diagnostics, "router:", err)
				} else {
					providers = strings.Join(configured, ",")
					fmt.Fprintf(output, "OpenCode providers for new plans: %s\n", providers)
				}
				continue
			case "/status", "/run", "/answer", "/handoff":
				if active == "" {
					fmt.Fprintln(diagnostics, "router: type a request to create a tracked plan first")
					continue
				}
				switch command {
				case "/status":
					args = []string{"status", "--track", active}
				case "/run":
					fields := strings.Fields(value)
					if len(fields) < 1 || len(fields) > 3 {
						fmt.Fprintln(diagnostics, "router: use /run TASK [RUNNER] [MODEL]")
						continue
					}
					args = []string{"task", "--track", active}
					if len(fields) >= 2 {
						args = append(args, "--via", fields[1])
					}
					if len(fields) == 3 {
						args = append(args, "--native-model", fields[2])
					}
					args = append(args, "run", fields[0])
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
				if command == "/plan" {
					line = value
				} else if strings.HasPrefix(command, "/") {
					fmt.Fprintf(diagnostics, "router: unknown command %s; use /help\n", command)
					continue
				}
				path := filepath.Join(store, "plan-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".json")
				args = []string{"plan", "--dir", project, "--track", path}
				if providers != "" {
					args = append(args, "--providers", providers)
				}
				args = append(args, "--", line)
				if err := dispatch(ctx, args, input, output, diagnostics); err != nil {
					fmt.Fprintln(diagnostics, "router:", err)
				}
				if _, err := os.Stat(path); err == nil {
					active = path
				}
				continue
			}
			if err := dispatch(ctx, args, input, output, diagnostics); err != nil {
				fmt.Fprintln(diagnostics, "router:", err)
			}
		}
	}
}
