package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var modelIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*/[a-zA-Z0-9][a-zA-Z0-9._/:@+-]*$`)

func validModelID(id string) bool {
	return modelIDPattern.MatchString(id) && !strings.HasSuffix(id, "/") && !strings.Contains(id, "//")
}

func modelProvider(id string) string {
	provider, _, _ := strings.Cut(id, "/")
	return provider
}

func providerList(value string) ([]string, error) {
	if value == "" {
		return []string{"nebius"}, nil
	}
	seen := make(map[string]bool)
	var providers []string
	for _, name := range strings.Split(value, ",") {
		name = strings.TrimSpace(name)
		if !validModelID(name+"/model") || strings.Contains(name, "/") || seen[name] {
			return nil, fmt.Errorf("invalid or duplicate provider %q", name)
		}
		seen[name] = true
		providers = append(providers, name)
	}
	return providers, nil
}

func discover(ctx context.Context, executable, directory string, providers []string) ([]model, error) {
	args := []string{"models", "--verbose", "--pure"}
	if len(providers) == 1 {
		args = append(args, providers[0])
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = directory
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list models in OpenCode (check /connect and /models): %w", err)
	}
	return parseInventory(output)
}

func parseInventory(output []byte) ([]model, error) {
	var models []model
	var id string
	var details bytes.Buffer
	readModel := func() error {
		if id == "" {
			return nil
		}
		var meta struct {
			API struct {
				ID string `json:"id"`
			} `json:"api"`
			Status string `json:"status"`
			Cost   struct {
				Input  *float64 `json:"input"`
				Output *float64 `json:"output"`
				Cache  struct {
					Read *float64 `json:"read"`
				} `json:"cache"`
			} `json:"cost"`
			Limit struct {
				Context int  `json:"context"`
				Output  *int `json:"output"`
			} `json:"limit"`
			Capabilities struct {
				Tools bool `json:"toolcall"`
				Input struct {
					Image bool `json:"image"`
				} `json:"input"`
			} `json:"capabilities"`
		}
		if err := json.Unmarshal(details.Bytes(), &meta); err != nil {
			return fmt.Errorf("parse OpenCode metadata for %s: %w", id, err)
		}
		if meta.Status == "deprecated" || meta.Limit.Context <= 0 {
			return nil
		}
		maxOutput := 0
		if meta.Limit.Output != nil {
			maxOutput = *meta.Limit.Output
			if maxOutput <= 0 {
				return nil
			}
		}
		models = append(models, model{
			ID: id, APIID: meta.API.ID, Context: meta.Limit.Context, MaxOutput: maxOutput,
			Tools: meta.Capabilities.Tools, Image: meta.Capabilities.Input.Image,
			Prices: prices{Input: meta.Cost.Input, Output: meta.Cost.Output, Cached: meta.Cost.Cache.Read},
			Source: "OpenCode metadata",
		})
		return nil
	}

	lines := bufio.NewScanner(bytes.NewReader(output))
	lines.Buffer(make([]byte, 4096), 2<<20)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if validModelID(line) {
			if err := readModel(); err != nil {
				return nil, err
			}
			id = line
			details.Reset()
		} else if id != "" {
			details.WriteString(line)
			details.WriteByte('\n')
		}
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if err := readModel(); err != nil {
		return nil, err
	}
	return models, nil
}

func runCommand(ctx context.Context, executable, directory, selected, prompt string, args ...string) *exec.Cmd {
	options := append([]string{"run", "--model", selected}, args...)
	cmd := exec.CommandContext(ctx, executable, options...)
	cmd.Dir = directory
	cmd.Stdin = strings.NewReader(prompt)
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

type usage struct {
	Steps  int      `json:"steps_observed"`
	Input  int64    `json:"input_tokens"`
	Output int64    `json:"output_tokens"`
	Cached int64    `json:"cached_input_tokens"`
	USD    *float64 `json:"reported_cost_usd,omitempty"`
}

type eventReader struct {
	Text                  strings.Builder
	Usage                 usage
	Error                 bool
	Diagnostics           io.Writer
	Problems              []string
	failedTools           map[string]bool
	consecutiveToolErrors int
	checkPassed           bool
}

func (reader *eventReader) reportProblem(source, message string) {
	message = strings.Join(strings.Fields(message), " ")
	if message == "" {
		message = "No details reported"
	}
	if len(message) > 1000 {
		message = strings.ToValidUTF8(message[:1000], "") + "…"
	}
	line := source + ": " + message
	if len(reader.Problems) == 6 {
		reader.Problems = reader.Problems[1:]
	}
	reader.Problems = append(reader.Problems, line)
	if reader.Diagnostics != nil {
		fmt.Fprintf(reader.Diagnostics, "[ERROR] %s\n", line)
	}
}

func (reader *eventReader) read(input io.Reader, output io.Writer) error {
	lines := bufio.NewScanner(input)
	lines.Buffer(make([]byte, 4096), 4<<20)
	cost := 0.0
	pricedSteps := 0
	for lines.Scan() {
		var event struct {
			Type  string          `json:"type"`
			Error json.RawMessage `json:"error"`
			Part  struct {
				Text  string `json:"text"`
				Tool  string `json:"tool"`
				State struct {
					Status   string `json:"status"`
					Error    string `json:"error"`
					Output   string `json:"output"`
					Metadata struct {
						Exit *int `json:"exit"`
					} `json:"metadata"`
				} `json:"state"`
				Cost   *float64 `json:"cost"`
				Tokens struct {
					Input  int64 `json:"input"`
					Output int64 `json:"output"`
					Cache  struct {
						Read int64 `json:"read"`
					} `json:"cache"`
				} `json:"tokens"`
			} `json:"part"`
		}
		if err := json.Unmarshal(lines.Bytes(), &event); err != nil {
			return fmt.Errorf("decode OpenCode event: %w", err)
		}
		switch event.Type {
		case "text":
			reader.Text.WriteString(event.Part.Text)
			reader.Text.WriteByte('\n')
			if output != nil {
				if _, err := fmt.Fprintln(output, event.Part.Text); err != nil {
					return err
				}
			}
		case "step_finish":
			reader.Usage.Steps++
			reader.Usage.Input += event.Part.Tokens.Input
			reader.Usage.Output += event.Part.Tokens.Output
			reader.Usage.Cached += event.Part.Tokens.Cache.Read
			if event.Part.Cost != nil && *event.Part.Cost >= 0 {
				cost += *event.Part.Cost
				pricedSteps++
			}
		case "error":
			reader.Error = true
			var failure struct {
				Message string `json:"message"`
				Data    struct {
					Message string `json:"message"`
				} `json:"data"`
			}
			var message string
			if json.Unmarshal(event.Error, &message) != nil {
				_ = json.Unmarshal(event.Error, &failure)
				message = failure.Data.Message
				if message == "" {
					message = failure.Message
				}
			}
			reader.reportProblem("OpenCode run", message)
		case "tool_use", "tool":
			part := event.Part
			if part.Tool == "bash" {
				exit := part.State.Metadata.Exit
				reader.checkPassed = part.State.Status == "completed" && exit != nil && *exit == 0
			}
			if part.State.Status == "error" {
				reader.reportProblem(part.Tool+" tool", part.State.Error)
				if reader.failedTools != nil {
					reader.failedTools[part.Tool] = true
					reader.consecutiveToolErrors++
					if reader.consecutiveToolErrors >= 3 {
						return errors.New("OpenCode stopped after three consecutive tool errors")
					}
				}
			} else if exit := part.State.Metadata.Exit; exit != nil && *exit != 0 {
				reader.reportProblem(fmt.Sprintf("%s exited with %d", part.Tool, *exit), part.State.Output)
			} else if part.State.Status == "completed" {
				delete(reader.failedTools, part.Tool)
				reader.consecutiveToolErrors = 0
			}
		}
	}
	if pricedSteps > 0 && pricedSteps == reader.Usage.Steps {
		reader.Usage.USD = &cost
	}
	return lines.Err()
}

func benchmarkCommand(ctx context.Context, executable, workspace, selected, prompt string) (eventReader, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := runCommand(ctx, executable, workspace, selected, prompt, "--pure", "--format", "json")
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "OPENCODE_PERMISSION=") {
			cmd.Env = append(cmd.Env, item)
		}
	}
	cmd.Env = append(cmd.Env, `OPENCODE_PERMISSION={"*":"deny","external_directory":"deny","read":"allow","glob":"allow","grep":"allow","edit":"allow","list":"allow","todowrite":"allow"}`)
	var reader eventReader
	err := streamTrackedRun(cmd, cancel, &reader, nil, false)
	return reader, err
}

func streamTrackedRun(cmd *exec.Cmd, cancel context.CancelFunc, reader *eventReader, output io.Writer, raw bool) error {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	var input io.Reader = stdout
	textOutput := output
	if raw {
		input = io.TeeReader(stdout, output)
		textOutput = nil
	}
	readErr := reader.read(input, textOutput)
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if reader.Error {
		return errors.New("OpenCode emitted an error event")
	}
	if readErr == nil && len(reader.failedTools) > 0 {
		return errors.Join(waitErr, errors.New("OpenCode finished with unresolved tool errors"))
	}
	return errors.Join(readErr, waitErr)
}

var sessionIDPattern = regexp.MustCompile(`^ses_[a-zA-Z0-9_-]+$`)

type sessionTokens struct {
	Total     int `json:"total"`
	Input     int `json:"input"`
	Output    int `json:"output"`
	Reasoning int `json:"reasoning"`
	Cache     struct {
		Read  int `json:"read"`
		Write int `json:"write"`
	} `json:"cache"`
}

func (tokens sessionTokens) count() int {
	return max(tokens.Total, tokens.Input+tokens.Output+tokens.Reasoning+tokens.Cache.Read+tokens.Cache.Write)
}

func estimateSession(ctx context.Context, options modelOptions, session string) (int, bool, error) {
	cmd := exec.CommandContext(ctx, options.Executable, "export", session, "--sanitize", "--pure")
	cmd.Dir = options.Directory
	output, err := cmd.Output()
	if err != nil {
		return 0, false, fmt.Errorf("read session metadata from OpenCode: %w", err)
	}
	return readSessionUsage(output)
}

func readSessionUsage(output []byte) (int, bool, error) {
	var session struct {
		Messages []struct {
			Info struct {
				Tokens sessionTokens `json:"tokens"`
			} `json:"info"`
			Parts []struct {
				Type   string        `json:"type"`
				MIME   string        `json:"mime"`
				Tokens sessionTokens `json:"tokens"`
			} `json:"parts"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(output, &session); err != nil {
		return 0, false, fmt.Errorf("decode OpenCode session metadata: %w", err)
	}
	last := 0
	image := false
	for _, message := range session.Messages {
		observed := message.Info.Tokens.count()
		for _, part := range message.Parts {
			if part.Type == "step-finish" && part.Tokens.count() > 0 {
				observed = part.Tokens.count()
			}
			if part.Type == "file" && strings.HasPrefix(part.MIME, "image/") {
				image = true
			}
		}
		if observed > 0 {
			last = observed
		}
	}
	if last == 0 {
		return 0, image, errors.New("session has no recorded token usage; provide --history-tokens explicitly")
	}
	if last > 20_000_000 {
		return 0, image, errors.New("session usage is too large for a reliable estimate; provide --history-tokens explicitly")
	}
	return last, image, nil
}
