package main

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestConfiguredModelsFromYAMLAcceptsBothForms(t *testing.T) {
	const raw = `
enabled: true
models:
  - gpt-oss:120b
  - id: oc-qwen-coder
    name: qwen3-coder:480b
    display_name: Qwen3 Coder 480B
  - id: ""
    name: ""
`
	var c config
	if err := yaml.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if len(c.Models) != 3 {
		t.Fatalf("entries=%d, want 3", len(c.Models))
	}
	if c.Models[0].ID != "gpt-oss:120b" || c.Models[0].Name != "gpt-oss:120b" {
		t.Fatalf("scalar entry not decoded: %+v", c.Models[0])
	}
	if c.Models[1].ID != "oc-qwen-coder" || c.Models[1].Name != "qwen3-coder:480b" || c.Models[1].DisplayName != "Qwen3 Coder 480B" {
		t.Fatalf("mapping entry not decoded: %+v", c.Models[1])
	}

	entries := configuredModels(c)
	if len(entries) != 2 {
		t.Fatalf("configured entries=%d, want 2 after dropping the empty entry", len(entries))
	}
	if entries[0].DisplayName != "gpt-oss:120b" {
		t.Fatalf("DisplayName=%q, want it to default to the id", entries[0].DisplayName)
	}
}

func TestAssembleModelsEmptyConfigPublishesNothing(t *testing.T) {
	if defaultModels == nil {
		t.Fatal("defaultModels must be an empty slice, not nil, so the intent is explicit")
	}
	models := assembleModels(config{})
	if len(models) != 0 {
		t.Fatalf("models=%d, want 0: an empty config must not invent a catalog", len(models))
	}
	if models == nil {
		t.Fatal("assembleModels must return an empty slice so the result marshals as [] instead of null")
	}
	setConfig(t, config{})
	envelopeRaw, err := modelStatic(nil)
	if err != nil {
		t.Fatalf("modelStatic: %v", err)
	}
	parsed := parseEnvelope(t, envelopeRaw)
	if !parsed.OK {
		t.Fatalf("ok=false: %s", envelopeRaw)
	}
	var response struct {
		Provider string            `json:"Provider"`
		Models   []json.RawMessage `json:"Models"`
	}
	if err := json.Unmarshal(parsed.Result, &response); err != nil {
		t.Fatalf("decode model response: %v", err)
	}
	if response.Provider != providerID {
		t.Fatalf("provider=%q, want %q", response.Provider, providerID)
	}
	if len(response.Models) != 0 {
		t.Fatalf("models=%d, want 0", len(response.Models))
	}
}

func TestAssembleModelsShapesModelInfo(t *testing.T) {
	c := config{Models: []ModelEntry{
		{ID: "oc-gpt-oss", Name: "gpt-oss:120b", DisplayName: "GPT-OSS 120B"},
		{Name: "glm-4.6"},
	}}
	models := assembleModels(c)
	if len(models) != 2 {
		t.Fatalf("models=%d, want 2", len(models))
	}
	first := models[0]
	if first.ID != "oc-gpt-oss" || first.Name != "gpt-oss:120b" || first.DisplayName != "GPT-OSS 120B" {
		t.Fatalf("unexpected model: %+v", first)
	}
	if first.Object != "model" || first.OwnedBy != providerID || !first.UserDefined {
		t.Fatalf("unexpected model metadata: %+v", first)
	}
	if len(first.SupportedGenerationMethods) != 1 || first.SupportedGenerationMethods[0] != "chat" {
		t.Fatalf("unexpected generation methods: %+v", first.SupportedGenerationMethods)
	}
	if models[1].ID != "glm-4.6" || models[1].Name != "glm-4.6" {
		t.Fatalf("name-only entry not normalized: %+v", models[1])
	}
}

func TestResolveUpstreamModel(t *testing.T) {
	c := config{Models: []ModelEntry{{ID: "oc-gpt-oss", Name: "gpt-oss:120b"}}}
	cases := []struct {
		name      string
		hostModel string
		want      string
	}{
		{name: "alias", hostModel: "oc-gpt-oss", want: "gpt-oss:120b"},
		{name: "alias case insensitive", hostModel: "OC-GPT-OSS", want: "gpt-oss:120b"},
		{name: "identity", hostModel: "gpt-oss:120b", want: "gpt-oss:120b"},
		{name: "unknown passes through", hostModel: "llama-3.3:70b", want: "llama-3.3:70b"},
		{name: "empty", hostModel: "   ", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveUpstreamModel(c, tc.hostModel); got != tc.want {
				t.Fatalf("resolveUpstreamModel(%q)=%q, want %q", tc.hostModel, got, tc.want)
			}
		})
	}
}

func TestModelStaticPublishesConfiguredCatalog(t *testing.T) {
	setConfig(t, config{Models: []ModelEntry{{ID: "oc-qwen", Name: "qwen3-coder:480b"}}})
	raw, err := modelStatic(nil)
	if err != nil {
		t.Fatalf("modelStatic: %v", err)
	}
	parsed := parseEnvelope(t, raw)
	if !parsed.OK {
		t.Fatalf("ok=false: %s", raw)
	}
	var response struct {
		Provider string `json:"Provider"`
		Models   []struct {
			ID   string `json:"ID"`
			Name string `json:"Name"`
		} `json:"Models"`
	}
	if err := json.Unmarshal(parsed.Result, &response); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if response.Provider != providerID || len(response.Models) != 1 {
		t.Fatalf("unexpected response: %+v", response)
	}
	if response.Models[0].ID != "oc-qwen" || response.Models[0].Name != "qwen3-coder:480b" {
		t.Fatalf("unexpected model: %+v", response.Models[0])
	}
}

func TestModelForAuthMatchesStatic(t *testing.T) {
	setConfig(t, config{Models: []ModelEntry{{ID: "gpt-oss:120b"}}})
	static, err := modelStatic(nil)
	if err != nil {
		t.Fatalf("modelStatic: %v", err)
	}
	forAuth, err := modelForAuth(nil)
	if err != nil {
		t.Fatalf("modelForAuth: %v", err)
	}
	if string(static) != string(forAuth) {
		t.Fatalf("model.for_auth must publish the same catalog:\nstatic=%s\nfor_auth=%s", static, forAuth)
	}
	if !strings.Contains(string(forAuth), "gpt-oss:120b") {
		t.Fatalf("catalog missing model: %s", forAuth)
	}
}
