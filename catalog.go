package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const catalogURL = "https://tokenfactory.nebius.com/api/public/models_info"

type catalog struct {
	FetchedAt time.Time         `json:"fetched_at"`
	Models    map[string]prices `json:"models"`
}

func readJSON(path string, target any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%s: expected one JSON value", path)
	}
	return nil
}

func writeJSON(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func saveJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".router-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := writeJSON(file, value)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func fetchCatalog(ctx context.Context, url string, client *http.Client) (catalog, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return catalog{}, err
	}
	response, err := client.Do(req)
	if err != nil {
		return catalog{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return catalog{}, fmt.Errorf("Nebius catalog returned HTTP %d", response.StatusCode)
	}

	var rows []struct {
		Status  string `json:"status"`
		Flavors []struct {
			ID         string   `json:"model_id"`
			Deprecated bool     `json:"deprecated"`
			Input      *float64 `json:"input_price_per_million_tokens"`
			Output     *float64 `json:"output_price_per_million_tokens"`
			Cached     *float64 `json:"input_cached_price_per_million_tokens"`
		} `json:"flavors"`
	}
	body := io.LimitReader(response.Body, 8<<20)
	if err := json.NewDecoder(body).Decode(&rows); err != nil {
		return catalog{}, fmt.Errorf("decode Nebius catalog: %w", err)
	}

	data := catalog{FetchedAt: time.Now().UTC(), Models: make(map[string]prices)}
	for _, row := range rows {
		if row.Status != "active" {
			continue
		}
		for _, flavor := range row.Flavors {
			price := prices{Input: flavor.Input, Output: flavor.Output, Cached: flavor.Cached}
			if flavor.ID == "" || flavor.Deprecated || !price.valid() {
				continue
			}
			if previous, ok := data.Models[flavor.ID]; ok {
				if *previous.Input > *price.Input {
					price.Input = previous.Input
				}
				if *previous.Output > *price.Output {
					price.Output = previous.Output
				}
				if previous.Cached == nil || price.Cached == nil {
					price.Cached = nil
				} else if *previous.Cached > *price.Cached {
					price.Cached = previous.Cached
				}
			}
			data.Models[flavor.ID] = price
		}
	}
	if len(data.Models) == 0 {
		return catalog{}, errors.New("Nebius catalog contained no active model with prices")
	}
	return data, nil
}

func applyPrices(models []model, data catalog, source string) {
	for i := range models {
		if p, ok := data.Models[models[i].APIID]; modelProvider(models[i].ID) == "nebius" && ok && p.valid() {
			models[i].Prices, models[i].Source = p, source
		}
	}
}

type modelOptions struct {
	Executable string
	Directory  string
	Providers  string
	Inventory  string
	Catalog    string
	Refresh    bool
}

func loadModels(ctx context.Context, options modelOptions, diagnostics io.Writer) ([]model, error) {
	var models []model
	if options.Inventory == "" {
		providers, err := providerList(options.Providers)
		if err != nil {
			return nil, err
		}
		models, err = discover(ctx, options.Executable, options.Directory, providers)
		if err != nil {
			return nil, err
		}
		wanted := make(map[string]bool)
		found := make(map[string]bool)
		for _, provider := range providers {
			wanted[provider] = true
		}
		eligible := models[:0]
		for _, m := range models {
			provider := modelProvider(m.ID)
			if wanted[provider] {
				found[provider] = true
				eligible = append(eligible, m)
			}
		}
		for _, provider := range providers {
			if !found[provider] {
				fmt.Fprintf(diagnostics, "No models available from %s in this OpenCode project.\n", provider)
			}
		}
		models = eligible
	} else {
		if options.Providers != "" {
			return nil, errors.New("choose either --providers or an offline --inventory")
		}
		if err := readJSON(options.Inventory, &models); err != nil {
			return nil, err
		}
	}

	seen := make(map[string]bool)
	withNebius := false
	for i := range models {
		m := &models[i]
		if !validModelID(m.ID) || seen[m.ID] || m.Context < 1 || m.MaxOutput < 0 {
			return nil, fmt.Errorf("invalid or duplicate model in inventory: %q", m.ID)
		}
		seen[m.ID] = true
		withNebius = withNebius || modelProvider(m.ID) == "nebius"
		if m.APIID == "" {
			_, m.APIID, _ = strings.Cut(m.ID, "/")
		}
		if options.Inventory != "" && m.Source == "" {
			m.Source = "inventory snapshot"
		}
	}
	if len(models) == 0 {
		return nil, errors.New("no models found from the selected providers; connect a provider in OpenCode or supply --inventory")
	}

	var data catalog
	switch {
	case options.Catalog != "":
		if err := readJSON(options.Catalog, &data); err != nil {
			return nil, err
		}
		if data.FetchedAt.IsZero() || len(data.Models) == 0 {
			return nil, errors.New("catalog snapshot must contain fetched_at and models")
		}
		applyPrices(models, data, "catalog snapshot "+data.FetchedAt.Format("2006-01-02"))
	case options.Inventory == "" && withNebius:
		cacheDir, cacheErr := os.UserCacheDir()
		cachePath := filepath.Join(cacheDir, "opencode-model-router", "nebius-catalog.json")
		if cacheErr == nil {
			_ = readJSON(cachePath, &data)
		}
		cached := len(data.Models) > 0 && !data.FetchedAt.IsZero()
		if !cached || time.Since(data.FetchedAt) >= 24*time.Hour || options.Refresh {
			fresh, err := fetchCatalog(ctx, catalogURL, &http.Client{Timeout: 8 * time.Second})
			if err == nil {
				data = fresh
				if cacheErr == nil {
					if err := saveJSON(cachePath, data); err != nil {
						fmt.Fprintf(diagnostics, "Could not cache Nebius prices: %v\n", err)
					}
				}
			} else if ctx.Err() != nil {
				return nil, ctx.Err()
			} else if cached {
				fmt.Fprintf(diagnostics, "Nebius catalog unavailable; using cached prices from %s.\n", data.FetchedAt.Format("2006-01-02"))
			} else {
				fmt.Fprintln(diagnostics, "Nebius catalog unavailable; using prices listed by OpenCode.")
			}
		}
		applyPrices(models, data, "Nebius catalog "+data.FetchedAt.Format("2006-01-02"))
	}
	return models, nil
}
