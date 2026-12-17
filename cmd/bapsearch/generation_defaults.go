package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/lesquoyb/bapsearch/internal/api"
	"github.com/lesquoyb/bapsearch/internal/config"
)

type generationDefaults struct {
	mu         sync.RWMutex
	configured *app
	scorerBase *app
	active     *app
	saved      savedGenerationDefaults
	path       string
	efforts    []string
}

type savedGenerationDefaults struct {
	// Scope overrides to the configured endpoint without persisting its URL.
	Endpoint string `json:"endpoint"`
	api.GenerationSettings
}

func loadGenerationDefaults(dir string, endpoint config.Endpoint, a *app) (*generationDefaults, error) {
	d := &generationDefaults{
		configured: a,
		scorerBase: a,
		active:     a,
		path:       filepath.Join(dir, "generation-defaults.json"),
		efforts:    reasoningEfforts(endpoint.Provider),
		saved: savedGenerationDefaults{
			Endpoint: fmt.Sprintf("%x", sha256.Sum256([]byte(endpoint.Provider+"\x00"+endpoint.BaseURL))),
		},
	}
	data, err := os.ReadFile(d.path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	var saved savedGenerationDefaults
	if err := json.Unmarshal(data, &saved); err != nil {
		return d, err
	}
	if saved.Endpoint == d.saved.Endpoint {
		if !d.validEffort(saved.ReasoningEffort) {
			return d, api.ErrInvalidReasoningEffort
		}
		d.saved = saved
		d.active = d.buildDefault(saved.GenerationSettings)
	}
	return d, nil
}

func (d *generationDefaults) currentApp() *app {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.active
}

func (d *generationDefaults) currentSettings() api.GenerationSettings {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.saved.GenerationSettings
}

func (d *generationDefaults) validEffort(effort string) bool {
	return effort == "" || slices.Contains(d.efforts, effort)
}

func (d *generationDefaults) update(ctx context.Context, next api.GenerationSettings) error {
	if !d.validEffort(next.ReasoningEffort) {
		return api.ErrInvalidReasoningEffort
	}
	if next.Model == d.configured.model {
		next.Model = ""
	}
	if next.Model != "" && next.Model != d.currentSettings().Model {
		if err := d.configured.checkModel(ctx, next.Model); err != nil {
			return err
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if next == d.saved.GenerationSettings {
		return nil
	}
	saved := d.saved
	saved.GenerationSettings = next
	if err := d.save(saved); err != nil {
		return err
	}
	d.saved = saved
	d.active = d.buildDefault(next)
	return nil
}

func (d *generationDefaults) buildDefault(settings api.GenerationSettings) *app {
	base := d.scorerBase
	if settings == (api.GenerationSettings{}) {
		return base
	}
	model := settings.Model
	if model == "" {
		model = d.configured.model
	}
	return base.variant(model, settings.ReasoningEffort)
}

func (d *generationDefaults) setScorerBase(a *app) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scorerBase = a
	d.active = d.buildDefault(d.saved.GenerationSettings)
}

func (d *generationDefaults) save(settings savedGenerationDefaults) error {
	return saveSettings(d.path, settings)
}

func saveSettings(path string, settings any) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := json.NewEncoder(file).Encode(settings); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
