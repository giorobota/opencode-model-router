package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func dependencyNotes(state *tracker, step *trackedStep) string {
	var notes strings.Builder
	for _, id := range step.DependsOn {
		upstream := state.step(id)
		if upstream.Note != "" {
			fmt.Fprintf(&notes, "\n\n### Handoff from %s\n\n%s", upstream.ID, upstream.Note)
		}
	}
	return notes.String()
}

func handoffMarkdown(state *tracker, step *trackedStep, fullPrompt bool) string {
	var brief strings.Builder
	fmt.Fprintf(&brief, "# Handoff for %s\n\n## Task\n\n%s\n", step.ID, step.Task)
	if state.Objective != "" {
		fmt.Fprintf(&brief, "\n## Overall request\n\n%s\n", state.Objective)
	}
	fmt.Fprintf(&brief, "\n## Workspace\n\n%s\n", state.Directory)
	if step.Deliver != "" {
		fmt.Fprintf(&brief, "\n## Expected handoff\n\n%s\n", step.Deliver)
	}
	fmt.Fprintln(&brief, "\n## Instructions\n\nRead the applicable repository instructions and accepted ADRs before editing. Preserve existing user changes and run the project's relevant checks.")
	if step.ReadOnly || strings.Contains(step.Prompt, "This is a read-only step.") {
		fmt.Fprintln(&brief, "\nThis task is read-only. Report findings and leave the files intact.")
	}
	if state.Project != nil && (len(state.Project.Included) != 0 || len(state.Project.Deferred) != 0) {
		fmt.Fprintln(&brief, "\n## Project references")
		for _, path := range state.Project.Included {
			fmt.Fprintf(&brief, "- %s\n", path)
		}
		for _, path := range state.Project.Deferred {
			fmt.Fprintf(&brief, "- %s (consult if relevant)\n", path)
		}
	}
	if len(step.DependsOn) > 0 {
		fmt.Fprintln(&brief, "\n## Dependencies")
		for _, id := range step.DependsOn {
			fmt.Fprintf(&brief, "- %s (%s)\n", id, state.step(id).State)
		}
		if notes := dependencyNotes(state, step); notes != "" {
			fmt.Fprintln(&brief, notes)
		}
	}
	if answers := promptAnswers(state.Questions); answers != "" {
		fmt.Fprintln(&brief, answers)
	}
	if fullPrompt || state.Objective == "" {
		fmt.Fprintf(&brief, "\n## Saved task prompt\n\n%s\n", step.Prompt)
	}
	return brief.String()
}

func handoffCommand(args []string, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("handoff", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	path := flags.String("track", defaultTracker, "plan tracker path")
	out := flags.String("out", "", "write a private Markdown file instead of printing it")
	prompt := flags.Bool("include-prompt", false, "include the full saved prompt and embedded project documents")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("handoff requires a tracked task ID")
	}
	state, err := readTracker(*path)
	if err != nil {
		return err
	}
	step := state.step(flags.Arg(0))
	if step == nil {
		return fmt.Errorf("unknown task %q", flags.Arg(0))
	}
	brief := handoffMarkdown(&state, step, *prompt)
	if *out == "" {
		_, err := io.WriteString(output, brief)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, brief)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(*out)
		return err
	}
	fmt.Fprintf(output, "Saved Markdown handoff to %s\n", *out)
	return nil
}
