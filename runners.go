package main

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

type runnerSelection struct {
	Name  string
	Model string
}

type runnerRequest struct {
	Directory string
	Prompt    string
	Model     string
	Files     []string
	ReadOnly  bool
	JSON      bool
	OpenCode  string
}

type runnerCommand struct {
	Command        *exec.Cmd
	OpenCodeEvents bool
}

type runnerAdapter func(context.Context, runnerRequest) (runnerCommand, error)

var runnerAdapters = map[string]runnerAdapter{
	"opencode": prepareOpenCode,
	"codex":    prepareCodex,
	"claude":   prepareClaude,
}

func (selection runnerSelection) adapter() (runnerAdapter, error) {
	adapter := runnerAdapters[selection.Name]
	if adapter == nil {
		return nil, fmt.Errorf("unknown runner %q (use opencode, codex, or claude)", selection.Name)
	}
	if selection.Model != "" {
		if selection.Name == "opencode" {
			return nil, fmt.Errorf("--native-model applies to Codex or Claude Code")
		}
		if strings.HasPrefix(selection.Model, "-") || strings.ContainsAny(selection.Model, " \t\r\n") {
			return nil, fmt.Errorf("--native-model must be a single model ID or alias")
		}
	}
	return adapter, nil
}

func prepareOpenCode(ctx context.Context, request runnerRequest) (runnerCommand, error) {
	if !validModelID(request.Model) {
		return runnerCommand{}, fmt.Errorf("task needs a model from the OpenCode plan; use a connected provider or an explicit native runner")
	}
	args := []string{"--format", "json"}
	for _, file := range request.Files {
		args = append(args, "--file", file)
	}
	return runnerCommand{
		Command:        runCommand(ctx, request.OpenCode, request.Directory, request.Model, request.Prompt, args...),
		OpenCodeEvents: true,
	}, nil
}

func prepareCodex(ctx context.Context, request runnerRequest) (runnerCommand, error) {
	sandbox := "workspace-write"
	if request.ReadOnly {
		sandbox = "read-only"
	}
	args := []string{"exec", "--sandbox", sandbox, "--skip-git-repo-check"}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.JSON {
		args = append(args, "--json")
	}
	args = append(args, "-")
	return prepareNative(ctx, "codex", request, args)
}

func prepareClaude(ctx context.Context, request runnerRequest) (runnerCommand, error) {
	args := []string{"--print"}
	if request.ReadOnly {
		args = append(args, "--permission-mode", "plan")
	}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.JSON {
		args = append(args, "--output-format", "stream-json", "--verbose")
	}
	return prepareNative(ctx, "claude", request, args)
}

func prepareNative(ctx context.Context, executable string, request runnerRequest, args []string) (runnerCommand, error) {
	if len(request.Files) > 0 {
		return runnerCommand{}, fmt.Errorf("native %s runs use text handoffs; use OpenCode for this task's attached files", executable)
	}
	path, err := exec.LookPath(executable)
	if err != nil {
		return runnerCommand{}, fmt.Errorf("required CLI %s was not found on PATH", executable)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = request.Directory
	cmd.Stdin = strings.NewReader(request.Prompt)
	cmd.WaitDelay = 3 * time.Second
	return runnerCommand{Command: cmd}, nil
}

func (run runnerCommand) execute(cancel context.CancelFunc, output, diagnostics io.Writer, raw bool) error {
	run.Command.Stderr = diagnostics
	if run.OpenCodeEvents {
		reader := eventReader{}
		return streamTrackedRun(run.Command, cancel, &reader, output, raw)
	}
	run.Command.Stdout = output
	return run.Command.Run()
}
