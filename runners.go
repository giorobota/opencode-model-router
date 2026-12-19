package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type runnerSelection struct {
	Name  string
	Model string
}

type runnerRequest struct {
	Directory               string
	Prompt                  string
	Model                   string
	Files                   []string
	ReadOnly                bool
	Implementation          bool
	JSON                    bool
	OpenCode                string
	IndependentVerification bool
}

type runnerCommand struct {
	Command                 *exec.Cmd
	OpenCodeEvents          bool
	IndependentVerification bool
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
	if request.Implementation && !request.ReadOnly {
		args = append(args, "--agent", "build")
	}
	for _, file := range request.Files {
		args = append(args, "--file", file)
	}
	cmd := runCommand(ctx, request.OpenCode, request.Directory, request.Model, request.Prompt, args...)
	if request.IndependentVerification {
		cmd.Env = append(cmd.Environ(), `OPENCODE_PERMISSION={"*":"deny","read":"allow","list":"allow","glob":"allow","grep":"allow","bash":"allow","external_directory":"deny","edit":"deny"}`)
	}
	return runnerCommand{
		Command:                 cmd,
		OpenCodeEvents:          true,
		IndependentVerification: request.IndependentVerification,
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
	if request.JSON || request.IndependentVerification {
		args = append(args, "--json")
	}
	args = append(args, "-")
	return prepareNative(ctx, "codex", request, args)
}

func prepareClaude(ctx context.Context, request runnerRequest) (runnerCommand, error) {
	args := []string{"--print"}
	if request.IndependentVerification {
		args = append(args, "--tools", "Read,Grep,Glob,Bash", "--allowedTools", "Read,Grep,Glob,Bash")
	} else if request.ReadOnly {
		args = append(args, "--permission-mode", "plan")
	}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.JSON || request.IndependentVerification {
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
	return runnerCommand{Command: cmd, IndependentVerification: request.IndependentVerification}, nil
}

func (run runnerCommand) execute(cancel context.CancelFunc, output, diagnostics io.Writer, raw bool) ([]string, string, error) {
	if run.OpenCodeEvents {
		var lock sync.Mutex
		stderr := lockedRunnerWriter{&lock, diagnostics}
		stdout := lockedRunnerWriter{&lock, output}
		run.Command.Stderr = stderr
		reader := eventReader{Diagnostics: stderr, failedTools: make(map[string]bool)}
		err := streamTrackedRun(run.Command, cancel, &reader, stdout, raw)
		var evidence string
		if run.IndependentVerification {
			text := reader.Text.String()
			if err == nil || strings.HasPrefix(lastVerificationLine(text), "OPTIMUS_VERDICT: FAIL") {
				var verdictErr error
				evidence, verdictErr = verificationResult(text, reader.checkPassed)
				err = errors.Join(err, verdictErr)
			}
		}
		return reader.Problems, evidence, err
	}
	run.Command.Stderr = diagnostics
	if run.IndependentVerification {
		evidence, err := run.verifyNative(cancel, output, raw)
		return nil, evidence, err
	}
	run.Command.Stdout = output
	return nil, "", run.Command.Run()
}

type lockedRunnerWriter struct {
	mu  *sync.Mutex
	out io.Writer
}

func (writer lockedRunnerWriter) Write(p []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.out.Write(p)
}
