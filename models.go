package main

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

// ModelEntry is one item of the plugin `models:` list. It accepts either a
// plain string, where the host-facing model id is the Ollama Cloud model name:
//
//	models:
//	  - gpt-oss:120b
//
// or a mapping that publishes a different host-facing id:
//
//	models:
//	  - id: ollama-gpt-oss
//	    name: gpt-oss:120b
//	    display_name: GPT-OSS 120B
type ModelEntry struct {
	// ID is the model identifier clients send to the host.
	ID string `yaml:"id"`
	// Name is the Ollama Cloud model name sent upstream in the chat payload.
	Name string `yaml:"name"`
	// DisplayName is the user-facing label; defaults to ID.
	DisplayName string `yaml:"display_name"`
}

// defaultModels is the fallback catalog used when `models:` is absent or empty.
//
// It is deliberately empty. A model name this plugin cannot verify against the
// live Ollama Cloud catalog must never be published as if it existed, and the
// plugin cannot call the catalog from model.static. Fill this list only with
// names verified against https://ollama.com/library (or an OpenAI-compatible
// GET {base_url}/v1/models response) and keep it small.
var defaultModels = []ModelEntry{}

// UnmarshalYAML accepts both the scalar and the mapping form of `models:`.
func (m *ModelEntry) UnmarshalYAML(value *yaml.Node) error {
	if value != nil && value.Kind == yaml.ScalarNode {
		var raw string
		if err := value.Decode(&raw); err != nil {
			return err
		}
		m.ID = strings.TrimSpace(raw)
		m.Name = m.ID
		return nil
	}
	type modelEntryYAML ModelEntry
	var raw modelEntryYAML
	if err := value.Decode(&raw); err != nil {
		return err
	}
	*m = ModelEntry(raw)
	return nil
}

// normalize fills the fields a config entry may omit.
func (m *ModelEntry) normalize() {
	m.ID = strings.TrimSpace(m.ID)
	m.Name = strings.TrimSpace(m.Name)
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	if m.ID == "" {
		m.ID = m.Name
	}
	if m.Name == "" {
		m.Name = m.ID
	}
	if m.DisplayName == "" {
		m.DisplayName = m.ID
	}
}

// configuredModels returns the normalized, non-empty model entries for c,
// preferring `models:` and falling back to defaultModels.
func configuredModels(c config) []ModelEntry {
	entries := c.Models
	if len(entries) == 0 {
		entries = defaultModels
	}
	out := make([]ModelEntry, 0, len(entries))
	for _, entry := range entries {
		entry.normalize()
		if entry.ID == "" {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// assembleModels builds the model catalog published through model.static.
// It returns an empty, non-nil slice when nothing is configured: the host then
// registers no models for this plugin instead of inventing a catalog.
func assembleModels(c config) []pluginapi.ModelInfo {
	entries := configuredModels(c)
	models := make([]pluginapi.ModelInfo, 0, len(entries))
	for _, entry := range entries {
		models = append(models, pluginapi.ModelInfo{
			ID:                         entry.ID,
			Object:                     "model",
			OwnedBy:                    providerID,
			Name:                       entry.Name,
			DisplayName:                entry.DisplayName,
			SupportedGenerationMethods: []string{"chat"},
			UserDefined:                true,
		})
	}
	return models
}

// resolveUpstreamModel maps a host-facing model id to the Ollama Cloud model
// name. Unknown ids pass through unchanged, so an id that is already an Ollama
// name keeps working without any configuration.
func resolveUpstreamModel(c config, hostModel string) string {
	model := strings.TrimSpace(hostModel)
	if model == "" {
		return ""
	}
	entries := configuredModels(c)
	for _, entry := range entries {
		if entry.ID == model {
			return entry.Name
		}
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.ID, model) {
			return entry.Name
		}
	}
	return model
}

// modelStatic answers model.static and model.for_auth. Both return the same
// catalog: Ollama Cloud exposes one account-wide model list, so per-auth
// discovery has nothing extra to add without calling the upstream API.
func modelStatic([]byte) ([]byte, error) {
	return envelope(pluginapi.ModelResponse{Provider: providerID, Models: assembleModels(current())}, nil)
}

func modelForAuth(raw []byte) ([]byte, error) {
	return modelStatic(raw)
}
