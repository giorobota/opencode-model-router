package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

func runNativeReview(ctx context.Context, name, directory, prompt string) (string, error) {
	request := runnerRequest{Directory: directory, Prompt: prompt, ReadOnly: true}
	if name == "claude" {
		run, err := prepareNative(ctx, name, request, []string{"--print", "--tools", ""})
		if err != nil {
			return "", err
		}
		text, err := run.Command.Output()
		return string(text), err
	}
	isolated, err := os.MkdirTemp("", "optimus-plan-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(isolated)
	request.Directory = isolated
	run, err := prepareCodex(ctx, request)
	if err != nil {
		return "", err
	}
	text, err := run.Command.Output()
	return string(text), err
}

func (run runnerCommand) verifyNative(cancel context.CancelFunc, output io.Writer, raw bool) (string, error) {
	stdout, err := run.Command.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := run.Command.Start(); err != nil {
		return "", err
	}
	verdict, passed, readErr := readNativeVerification(stdout, output, raw)
	if readErr != nil {
		cancel()
	}
	if err := errors.Join(readErr, run.Command.Wait()); err != nil {
		return "", err
	}
	return verificationResult(verdict, passed)
}

func readNativeVerification(input io.Reader, output io.Writer, raw bool) (string, bool, error) {
	var verdict string
	var passed bool
	var lastBash string
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var event struct {
			Type    string `json:"type"`
			Result  string `json:"result"`
			IsError bool   `json:"is_error"`
			Item    struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ExitCode *int   `json:"exit_code"`
			} `json:"item"`
			Message struct {
				Content []struct {
					Type      string `json:"type"`
					ID        string `json:"id"`
					Name      string `json:"name"`
					ToolUseID string `json:"tool_use_id"`
					IsError   bool   `json:"is_error"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return "", false, fmt.Errorf("decode native verification event: %w", err)
		}
		if raw {
			if _, err := fmt.Fprintln(output, scanner.Text()); err != nil {
				return "", false, err
			}
		}
		switch event.Type {
		case "error", "turn.failed":
			return "", false, errors.New("native verifier emitted a failed turn")
		case "item.completed":
			switch event.Item.Type {
			case "agent_message":
				verdict = event.Item.Text
			case "command_execution":
				passed = event.Item.ExitCode != nil && *event.Item.ExitCode == 0
			}
		case "assistant", "user":
			for _, part := range event.Message.Content {
				if part.Type == "tool_use" && part.Name == "Bash" {
					lastBash, passed = part.ID, false
				} else if part.Type == "tool_result" && lastBash != "" && part.ToolUseID == lastBash {
					passed = !part.IsError
				}
			}
		case "result":
			if event.IsError {
				return "", false, errors.New("Claude verification returned an error")
			}
			verdict = event.Result
		}
	}
	if verdict != "" && !raw {
		if _, err := fmt.Fprintln(output, verdict); err != nil {
			return "", false, err
		}
	}
	return verdict, passed, scanner.Err()
}
