package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

const defaultDesignURL = "http://127.0.0.1:7456"

var designProviders = []string{"vercel-self", "cloudflare-pages"}
var designID = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

type openDesign struct {
	base   string
	client *http.Client
}

func connectOpenDesign(ctx context.Context, endpoint string) (openDesign, error) {
	if endpoint == "" {
		endpoint = os.Getenv("OD_DAEMON_URL")
	}
	if endpoint == "" {
		socket := os.Getenv("OD_SIDECAR_IPC_PATH")
		if socket == "" {
			socket = "/tmp/open-design/ipc/release-stable/daemon.sock"
		}
		endpoint = designSidecarURL(ctx, socket)
	}
	if endpoint == "" {
		endpoint = defaultDesignURL
	}
	base, err := url.Parse(endpoint)
	if err != nil || base.Scheme != "http" || base.User != nil ||
		(base.Path != "" && base.Path != "/") || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return openDesign{}, errors.New("Open Design needs a loopback HTTP URL, such as http://127.0.0.1:7456")
	}
	host := base.Hostname()
	if host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return openDesign{}, errors.New("Open Design needs a loopback HTTP URL")
	}
	// Use a direct connection and keep design briefs on the local daemon.
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return openDesign{base: strings.TrimSuffix(base.String(), "/"), client: client}, nil
}

func designSidecarURL(ctx context.Context, socket string) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return ""
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return ""
	}
	if _, err := io.WriteString(conn, "{\"type\":\"status\"}\n"); err != nil {
		return ""
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 8192)).ReadBytes('\n')
	if err != nil {
		return ""
	}
	var status struct {
		OK     bool `json:"ok"`
		Result struct {
			URL string `json:"url"`
		} `json:"result"`
	}
	if json.Unmarshal(line, &status) != nil || !status.OK {
		return ""
	}
	return status.Result.URL
}

func (design openDesign) request(ctx context.Context, method, endpoint string, payload, result any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, design.base+endpoint, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := design.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("connect to Open Design at %s (open the app or set OD_DAEMON_URL): %w", design.base, err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var failure struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&failure)
		if failure.Error.Message != "" {
			return fmt.Errorf("Open Design %s %s: %s", method, endpoint, failure.Error.Message)
		}
		return fmt.Errorf("Open Design %s %s: HTTP %d", method, endpoint, res.StatusCode)
	}
	if result == nil {
		_, err := io.Copy(io.Discard, io.LimitReader(res.Body, 8192))
		return err
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(result); err != nil {
		return fmt.Errorf("decode Open Design %s: %w", endpoint, err)
	}
	return nil
}

func (design openDesign) configured(ctx context.Context, provider string) (bool, error) {
	var config struct {
		Configured *bool `json:"configured"`
	}
	err := design.request(ctx, http.MethodGet, "/api/deploy/config?providerId="+url.QueryEscape(provider), nil, &config)
	if err != nil {
		return false, err
	}
	if config.Configured == nil {
		return false, errors.New("Open Design omitted deployment configuration status")
	}
	return *config.Configured, nil
}

func (design openDesign) deployProvider(ctx context.Context, provider string) (string, error) {
	providers := designProviders
	if provider != "" {
		providers = []string{provider}
	}
	for _, id := range providers {
		configured, err := design.configured(ctx, id)
		if err != nil {
			return "", err
		}
		if configured {
			return id, nil
		}
	}
	return "", errors.New("no matching publishing provider is configured in Open Design; configure Vercel or Cloudflare Pages in the app")
}

func validDesignID(id string) bool {
	return designID.MatchString(id) && strings.Trim(id, ".") != ""
}

func (design openDesign) buildSite(ctx context.Context, name, agent, modelID, brief string, diagnostics io.Writer) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	id := "router-" + hex.EncodeToString(random[:])
	project := map[string]any{
		"id": id, "name": name, "conversationMode": "design", "skipDiscoveryBrief": true,
		"skillId":  "web-prototype",
		"metadata": map[string]string{"kind": "prototype", "platform": "responsive"},
	}
	if err := design.request(ctx, http.MethodPost, "/api/projects", project, nil); err != nil {
		return "", err
	}
	fmt.Fprintf(diagnostics, "%s Project %s\n", consoleStyle(diagnostics, "1;36", "[DESIGN]"), id)
	message := "Create a responsive static website in this Open Design project. Use the absolute project directory supplied by Open Design for all file writes, even if the shell starts elsewhere. Write index.html and its required files inside that directory. If a template asset is unavailable, build the HTML directly. Do not deploy the site.\n\nSite brief:\n" + brief
	// Open Design recognizes this header as a completed discovery brief.
	run := map[string]string{
		"projectId": id, "sessionMode": "design", "skillId": "web-prototype", "message": message,
		"currentPrompt": "[form answers - task-type]\ntaskType: Prototype\nbrand: Use the brief and choose defaults for any unspecified visual details.\n\n" + message,
	}
	if agent != "" {
		run["agentId"] = agent
	}
	if modelID != "" {
		run["model"] = modelID
	}
	var started struct {
		RunID string `json:"runId"`
	}
	if err := design.request(ctx, http.MethodPost, "/api/runs", run, &started); err != nil {
		return id, err
	}
	if !validDesignID(started.RunID) {
		return id, errors.New("Open Design did not return a valid run ID")
	}
	fmt.Fprintf(diagnostics, "%s Run %s\n", consoleStyle(diagnostics, "1;36", "[DESIGN]"), started.RunID)
	endpoint := "/api/runs/" + started.RunID
	err := design.waitForSite(ctx, endpoint)
	if ctx.Err() != nil {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if cancelErr := design.request(cancelCtx, http.MethodPost, endpoint+"/cancel", nil, nil); cancelErr != nil {
			fmt.Fprintf(diagnostics, "Could not cancel Open Design run %s: %v\n", started.RunID, cancelErr)
		}
	}
	if err != nil {
		return id, err
	}
	return id, design.checkSiteFile(ctx, id, "index.html")
}

func (design openDesign) waitForSite(ctx context.Context, endpoint string) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		var run struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		if err := design.request(ctx, http.MethodGet, endpoint, nil, &run); err != nil {
			return err
		}
		switch run.Status {
		case "succeeded":
			return nil
		case "failed", "canceled":
			return fmt.Errorf("Open Design run %s: %s", run.Status, run.Error)
		case "queued", "running":
		default:
			return fmt.Errorf("unexpected Open Design run status %q", run.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (design openDesign) checkSiteFile(ctx context.Context, project, entry string) error {
	var listing struct {
		Files []struct {
			Name string `json:"name"`
		} `json:"files"`
	}
	if err := design.request(ctx, http.MethodGet, "/api/projects/"+project+"/files", nil, &listing); err != nil {
		return err
	}
	for _, file := range listing.Files {
		if file.Name == entry {
			return nil
		}
	}
	return fmt.Errorf("Open Design project %s does not contain %s", project, entry)
}

func (design openDesign) publishSite(ctx context.Context, project, entry, provider string, output io.Writer) error {
	var deployment struct {
		URL     string `json:"url"`
		Status  string `json:"status"`
		Message string `json:"statusMessage"`
	}
	payload := map[string]string{"fileName": entry, "providerId": provider}
	if err := design.request(ctx, http.MethodPost, "/api/projects/"+project+"/deploy", payload, &deployment); err != nil {
		return err
	}
	if deployment.Status == "failed" || deployment.Status == "error" {
		return fmt.Errorf("deployment %s: %s", deployment.Status, deployment.Message)
	}
	link, err := url.Parse(deployment.URL)
	if err != nil || link.Host == "" || (link.Scheme != "https" && link.Scheme != "http") {
		return errors.New("Open Design did not return a deployment URL")
	}
	fmt.Fprintf(output, "%s %s (%s, %s)\n", consoleStyle(output, "1;32", "[DEPLOYMENT]"), link, provider, deployment.Status)
	return nil
}

func validSiteEntry(entry string) bool {
	return entry == path.Clean(entry) && !strings.HasPrefix(entry, "../") && !strings.HasPrefix(entry, "/") &&
		!strings.Contains(entry, "\\") && strings.EqualFold(path.Ext(entry), ".html")
}
