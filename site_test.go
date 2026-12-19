package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSiteDesignAndPublish(t *testing.T) {
	for _, tc := range []struct {
		name       string
		publish    bool
		configured bool
		wantError  string
	}{
		{name: "design only"},
		{name: "design and deploy", publish: true, configured: true},
		{name: "provider missing", publish: true, wantError: "no matching publishing provider"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			var project string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method+" "+r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				payload := make(map[string]any)
				switch r.Method + " " + r.URL.Path {
				case "GET /api/deploy/config":
					if r.URL.Query().Get("providerId") != "cloudflare-pages" {
						t.Error("published through wrong provider")
					}
					fmt.Fprintf(w, `{"configured":%t}`, tc.configured)
				case "POST /api/projects":
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Error(err)
					}
					project, _ = payload["id"].(string)
					if !validDesignID(project) || payload["name"] != "Juniper" || payload["conversationMode"] != "design" {
						t.Errorf("invalid project request: %v", payload)
					}
					fmt.Fprintln(w, "{}")
				case "POST /api/runs":
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Error(err)
					}
					if payload["projectId"] != project || payload["agentId"] != "codex" || payload["model"] != "test-model" || !strings.Contains(fmt.Sprint(payload["message"]), "A bakery site") {
						t.Errorf("invalid run request: %v", payload)
					}
					w.WriteHeader(http.StatusAccepted)
					fmt.Fprintln(w, `{"runId":"test-run"}`)
				case "GET /api/runs/test-run":
					fmt.Fprintln(w, `{"status":"succeeded"}`)
				case "GET /api/projects/" + project + "/files":
					fmt.Fprintln(w, `{"files":[{"name":"index.html"}]}`)
				case "POST /api/projects/" + project + "/deploy":
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Error(err)
					}
					if payload["fileName"] != "index.html" || payload["providerId"] != "cloudflare-pages" {
						t.Errorf("invalid deployment request: %v", payload)
					}
					fmt.Fprintln(w, `{"url":"https://example.com","status":"ready"}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			args := []string{"site", "design", "--daemon-url", server.URL, "--name", "Juniper", "--agent", "codex", "--model", "test-model"}
			if tc.publish {
				args = append(args, "--publish", "--provider", "cloudflare-pages")
			}
			var stdout, stderr bytes.Buffer
			err := dispatch(context.Background(), append(args, "A bakery site"), strings.NewReader(""), &stdout, &stderr)
			server.Close()
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || len(requests) != 1 {
					t.Fatalf("got %v, requests %v", err, requests)
				}
				return
			}
			if err != nil || !strings.Contains(stdout.String(), "/api/projects/"+project+"/files/index.html") {
				t.Fatalf("site failed: %v\n%s\n%s", err, &stdout, &stderr)
			}
			deployed := strings.Contains(stdout.String(), "https://example.com")
			wantRequests := 4
			if tc.publish {
				wantRequests = 6
			}
			if deployed != tc.publish || len(requests) != wantRequests {
				t.Fatalf("unexpected deployment result %q, requests %v", stdout.String(), requests)
			}
		})
	}
}
