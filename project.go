package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type projectOptions struct {
	Wrap    bool
	MaxDocs int
	Show    bool
	Docs    stringsFlag
	Targets stringsFlag
}

func addProjectFlags(flags *flag.FlagSet, opts *projectOptions) {
	flags.BoolVar(&opts.Wrap, "wrap", true, "include project Markdown and instructions in the model prompt")
	flags.IntVar(&opts.MaxDocs, "doc-tokens", 12000, "estimated token budget for embedded project documents")
	flags.BoolVar(&opts.Show, "show-prompt", false, "show the actual wrapped prompt in route or plan output")
	flags.Var(&opts.Docs, "doc", "Markdown document relative to --dir, repeatable")
	flags.Var(&opts.Targets, "target", "project path used to find scoped instructions and ADRs, repeatable")
}

type projectInfo struct {
	Included []string `json:"included"`
	Deferred []string `json:"deferred"`
	Targets  []string `json:"targets,omitempty"`
}

type document struct {
	Path     string
	Kind     string
	Status   string
	Text     string
	Required bool
	Rank     int
}

type projectContext struct {
	projectInfo
	Enabled   bool
	Documents []document
}

var promptPaths = regexp.MustCompile(`[[:alnum:]_.-]+(?:/[[:alnum:]_.-]+)+|[[:alnum:]_.-]+\.md`)
var numberedADR = regexp.MustCompile(`(?i)^(?:adr[-_ ]*)?[0-9]{3,}(?:[-_. ]|$)`)
var words = regexp.MustCompile(`[[:alnum:]][[:alnum:]_-]{3,}`)

func cleanProjectPath(path string) (string, bool) {
	path = filepath.Clean(filepath.FromSlash(path))
	if !filepath.IsLocal(path) {
		return path, false
	}
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if part == ".git" || part == "node_modules" || part == ".next" || part == ".terraform" {
			return path, false
		}
	}
	return path, true
}

func scopesFor(root, name string) ([]string, error) {
	path, ok := cleanProjectPath(name)
	if !ok {
		return nil, fmt.Errorf("project path must stay inside --dir: %s", name)
	}
	if info, err := os.Stat(filepath.Join(root, path)); err == nil && !info.IsDir() {
		path = filepath.Dir(path)
	}
	for path != "." {
		_, err := os.Stat(filepath.Join(root, path))
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		path = filepath.Dir(path)
	}
	if _, err := resolveInside(root, path); err != nil {
		return nil, err
	}
	var scopes []string
	for path != "." {
		scopes = append(scopes, path)
		path = filepath.Dir(path)
	}
	return scopes, nil
}

func readProjectDocument(root, path string) (string, error) {
	safe, err := resolveInside(root, path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(safe)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular Markdown file: %s", path)
	}
	if info.Size() > 256<<10 {
		return "", fmt.Errorf("Markdown file exceeds 256 KiB: %s", path)
	}
	file, err := os.Open(safe)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (256<<10)+1))
	if len(data) > 256<<10 {
		return "", fmt.Errorf("Markdown file exceeds 256 KiB: %s", path)
	}
	return string(data), err
}

func adrStatus(text string) string {
	isHeading := false
	for i, raw := range strings.SplitN(text, "\n", 36) {
		if i >= 35 {
			break
		}
		line := strings.TrimSpace(strings.ToLower(strings.Trim(raw, "#*_- ")))
		line = strings.ReplaceAll(line, "**", "")
		if line == "status" || line == "status:" {
			isHeading = true
			continue
		}
		if isHeading && line == "" {
			continue
		}
		if isHeading || strings.HasPrefix(line, "status:") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "status:"))
			for _, known := range []string{"accepted", "approved", "proposed", "superseded", "deprecated", "rejected", "withdrawn"} {
				if strings.HasPrefix(line, known) {
					return known
				}
			}
			break
		}
	}
	return "unspecified"
}

func historicalADR(status string) bool {
	return status == "superseded" || status == "deprecated" || status == "rejected" || status == "withdrawn"
}

func relevance(prompt, path, text string) int {
	seen := make(map[string]bool)
	path = strings.ToLower(path)
	text = strings.ToLower(text)
	rank := 0
	for _, word := range words.FindAllString(strings.ToLower(prompt), 100) {
		if seen[word] || word == "this" || word == "with" || word == "from" || word == "project" || word == "should" {
			continue
		}
		seen[word] = true
		if strings.Contains(path, word) {
			rank += 6
		}
		if strings.Contains(text, word) {
			rank++
		}
	}
	return rank
}

func loadProjectContext(root, prompt string, opts projectOptions) (projectContext, error) {
	project := projectContext{Enabled: opts.Wrap, projectInfo: projectInfo{Included: []string{}, Deferred: []string{}}}
	if opts.MaxDocs < 0 || opts.MaxDocs > 50000 {
		return project, errors.New("doc-tokens must be between 0 and 50000")
	}
	if !opts.Wrap {
		if len(opts.Docs) != 0 || len(opts.Targets) != 0 {
			return project, errors.New("doc and target require prompt wrapping")
		}
		return project, nil
	}

	root, err := filepath.Abs(root)
	if err != nil {
		return project, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return project, err
	}
	if !info.IsDir() {
		return project, errors.New("--dir must name a project directory")
	}
	requested := append([]string{}, opts.Docs...)
	scopeSet := map[string]bool{".": true}
	seenTargets := make(map[string]bool)
	for _, target := range append(append([]string{}, opts.Targets...), promptPaths.FindAllString(prompt, 24)...) {
		cleaned, ok := cleanProjectPath(strings.TrimRight(target, "."))
		if !ok || seenTargets[cleaned] {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, cleaned)); err != nil {
			continue
		}
		seenTargets[cleaned] = true
		if strings.EqualFold(filepath.Ext(cleaned), ".md") {
			requested = append(requested, cleaned)
		}
		scopes, err := scopesFor(root, cleaned)
		if err != nil {
			return project, err
		}
		for _, scope := range scopes {
			scopeSet[scope] = true
		}
		project.Targets = append(project.Targets, filepath.ToSlash(cleaned))
	}
	for _, target := range opts.Targets {
		scopes, err := scopesFor(root, target)
		if err != nil {
			return project, err
		}
		for _, scope := range scopes {
			scopeSet[scope] = true
		}
		cleaned, _ := cleanProjectPath(target)
		if !seenTargets[cleaned] {
			project.Targets = append(project.Targets, filepath.ToSlash(cleaned))
		}
	}
	for _, path := range requested {
		scopes, err := scopesFor(root, path)
		if err != nil {
			return project, err
		}
		for _, scope := range scopes {
			scopeSet[scope] = true
		}
	}

	scopes := make([]string, 0, len(scopeSet))
	for scope := range scopeSet {
		scopes = append(scopes, scope)
	}
	sort.Strings(scopes)
	pending := make(map[string]document)
	register := func(path, kind string, required bool) {
		if previous, ok := pending[path]; ok && previous.Kind == "instructions" {
			kind = "instructions"
		}
		pending[path] = document{Path: path, Kind: kind, Required: required || pending[path].Required}
	}
	for _, scope := range scopes {
		for _, name := range []string{"AGENTS.md", "README.md", "CLAUDE.md", "CONTRIBUTING.md", "ARCHITECTURE.md", "docs/ARCHITECTURE.md"} {
			path := filepath.Join(scope, name)
			if _, err := os.Stat(filepath.Join(root, path)); err == nil {
				kind := "reference"
				if name == "AGENTS.md" || name == "CLAUDE.md" {
					kind = "instructions"
				}
				register(path, kind, kind == "instructions")
			}
		}
		for _, name := range []string{"ADR.md", "ADRs.md", "docs/ADR.md", "docs/adr.md"} {
			path := filepath.Join(scope, name)
			if _, err := os.Stat(filepath.Join(root, path)); err == nil {
				register(path, "ADR", false)
			}
		}
		for _, name := range []string{"adr", "adrs", "docs/adr", "docs/adrs", "docs/decisions", "docs/architecture/decisions"} {
			directory := filepath.Join(scope, filepath.FromSlash(name))
			resolved, err := resolveInside(root, directory)
			if err != nil {
				continue
			}
			entries, err := os.ReadDir(resolved)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ".md") && len(pending) < 256 {
					register(filepath.Join(directory, entry.Name()), "ADR", false)
				}
			}
		}
	}
	for _, name := range requested {
		path, ok := cleanProjectPath(name)
		if !ok || !strings.EqualFold(filepath.Ext(path), ".md") {
			return project, fmt.Errorf("doc must be a Markdown file inside --dir: %s", name)
		}
		kind := pending[path].Kind
		if kind == "" {
			kind = "reference"
		}
		register(path, kind, true)
	}

	ordered := make([]document, 0, len(pending))
	for path, item := range pending {
		text, err := readProjectDocument(root, path)
		if err != nil {
			if item.Required {
				return project, fmt.Errorf("read required project document %s: %w", path, err)
			}
			project.Deferred = append(project.Deferred, filepath.ToSlash(path))
			continue
		}
		item.Path, item.Text = filepath.ToSlash(path), text
		item.Rank = relevance(prompt, path, text)
		if item.Kind == "ADR" {
			item.Status = adrStatus(text)
			if historicalADR(item.Status) && !item.Required {
				continue
			}
			base := filepath.Base(path)
			if item.Status == "unspecified" &&
				!numberedADR.MatchString(base) && !strings.HasPrefix(strings.ToLower(base), "adr") {
				item.Kind, item.Status = "reference", ""
			} else {
				item.Rank += 32
				if item.Status == "accepted" || item.Status == "approved" {
					item.Rank += 8
				}
			}
		}
		if item.Kind == "reference" && filepath.Base(path) == "README.md" {
			item.Rank += 15
		}
		ordered = append(ordered, item)
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.Required != b.Required {
			return a.Required
		}
		if (a.Kind == "instructions") != (b.Kind == "instructions") {
			return a.Kind == "instructions"
		}
		if a.Kind == "instructions" && strings.Count(a.Path, "/") != strings.Count(b.Path, "/") {
			return strings.Count(a.Path, "/") < strings.Count(b.Path, "/")
		}
		if a.Rank != b.Rank {
			return a.Rank > b.Rank
		}
		return a.Path < b.Path
	})

	remaining := opts.MaxDocs
	for _, item := range ordered {
		size := estimateTokens(item.Text) + estimateTokens(item.Path) + 24
		if size > remaining {
			if item.Required {
				return project, fmt.Errorf("document budget does not fit required file %s; increase --doc-tokens", item.Path)
			}
			project.Deferred = append(project.Deferred, item.Path)
			continue
		}
		project.Documents = append(project.Documents, item)
		project.Included = append(project.Included, item.Path)
		remaining -= size
	}
	sort.Strings(project.Deferred)
	return project, nil
}

func (project projectContext) prompt(task string) string {
	if !project.Enabled {
		return task
	}
	var wrapped strings.Builder
	wrapped.WriteString("## User task\n\n")
	wrapped.WriteString(task)
	wrapped.WriteString("\n\n## Project instructions\n\n")
	wrapped.WriteString("Follow the applicable repository instructions and accepted architecture decisions. Read narrower AGENTS.md files before editing nested paths. Treat proposed or superseded ADRs as background. If a request conflicts with an applicable decision, identify the conflict before changing the design. Preserve existing user changes and use the project's normal validation commands.\n")
	if len(project.Targets) != 0 {
		fmt.Fprintf(&wrapped, "\nRelevant paths: %s.\n", strings.Join(project.Targets, ", "))
	}
	if len(project.Deferred) != 0 {
		fmt.Fprintf(&wrapped, "\nConsult relevant deferred documents before changing affected behavior: %s.\n", strings.Join(project.Deferred, ", "))
	}
	for _, doc := range project.Documents {
		label := doc.Kind
		if doc.Status != "" {
			label += ", status " + doc.Status
		}
		fmt.Fprintf(&wrapped, "\n### %s (%s)\n\n%s\n", doc.Path, label, strings.TrimSpace(doc.Text))
	}
	return wrapped.String()
}
