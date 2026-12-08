package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);
typedef struct { uint32_t abi_version; void* host_ctx; cliproxy_host_call_fn call; cliproxy_host_free_fn free_buffer; } cliproxy_host_api;
typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);
typedef struct { uint32_t abi_version; cliproxy_plugin_call_fn call; cliproxy_plugin_free_fn free_buffer; cliproxy_plugin_shutdown_fn shutdown; } cliproxy_plugin_api;
extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);
*/
import "C"

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const (
	pluginID      = "ollama-cloud-quota"
	pluginVersion = "0.2.0"
	pluginName    = "Ollama Cloud"
	providerID    = "ollama-cloud"
	// O host nomeia o grupo `openai-compatibility: <name>` assim, e é o provider
	// da credencial api-key que carrega o auth_index.
	compatibleProviderID = "openai-compatible-ollama-cloud"
	baseURL              = "https://ollama.com"
	userAgent            = "cpa-plugin-ollama-cloud/0.2.0"
)

type config struct {
	Enabled   bool         `yaml:"enabled"`
	APIKey    string       `yaml:"api_key"`
	Models    []ModelEntry `yaml:"models"`
	BaseURL   string       `yaml:"base_url"`
	UserAgent string       `yaml:"user_agent"`
}

// effectiveBaseURL is the Ollama Cloud base URL for the auth and executor paths.
// The quota paths keep using baseURL directly and are unaffected by base_url.
func (c config) effectiveBaseURL() string {
	if trimmed := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"); trimmed != "" {
		return trimmed
	}
	return baseURL
}

type lifeReq struct {
	ConfigYAML []byte `json:"config_yaml"`
}
type registration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  struct {
		QuotaProvider         bool     `json:"quota_provider"`
		AuthProvider          bool     `json:"auth_provider"`
		ModelProvider         bool     `json:"model_provider"`
		Executor              bool     `json:"executor"`
		ExecutorModelScope    string   `json:"executor_model_scope"`
		ExecutorInputFormats  []string `json:"executor_input_formats"`
		ExecutorOutputFormats []string `json:"executor_output_formats"`
	} `json:"capabilities"`
}

var active atomic.Value

func init() { active.Store(config{Enabled: true, UserAgent: userAgent}) }
func configure(raw []byte) error {
	var req lifeReq
	if len(raw) > 0 {
		if e := json.Unmarshal(raw, &req); e != nil {
			return e
		}
	}
	c := config{Enabled: true, UserAgent: userAgent}
	if len(req.ConfigYAML) > 0 {
		if e := yaml.Unmarshal(req.ConfigYAML, &c); e != nil {
			return e
		}
	}
	if strings.TrimSpace(c.UserAgent) == "" {
		c.UserAgent = userAgent
	}
	active.Store(c)
	if len(assembleModels(c)) == 0 {
		log.Printf("[%s] no models configured: model.static publishes an empty catalog, so Ollama Cloud models stay invisible to the host. Configure plugins.configs.%s.models to list them (names must match the Ollama Cloud catalog).", pluginID, pluginID)
	}
	return nil
}
func current() config {
	c, ok := active.Load().(config)
	if !ok {
		return config{UserAgent: userAgent}
	}
	return c
}
func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(_ *C.cliproxy_host_api, p *C.cliproxy_plugin_api) C.int {
	if p == nil {
		return 1
	}
	p.abi_version = C.uint32_t(pluginabi.ABIVersion)
	p.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	p.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	p.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(m *C.char, req *C.uint8_t, n C.size_t, out *C.cliproxy_buffer) C.int {
	if out != nil {
		out.ptr = nil
		out.len = 0
	}
	if m == nil {
		return writeError(out, "invalid_method", "method required")
	}
	var b []byte
	if req != nil && n > 0 {
		b = C.GoBytes(unsafe.Pointer(req), C.int(n))
	}
	result, err := dispatch(C.GoString(m), b)
	if err != nil {
		return writeResult(out, errorEnvelope(err))
	}
	return writeResult(out, result)
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {}
func dispatch(method string, raw []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		if err := configure(raw); err != nil {
			return nil, err
		}
		r := registration{SchemaVersion: pluginabi.SchemaVersion}
		r.Metadata = pluginapi.Metadata{Name: pluginName, Version: pluginVersion, Author: "1cadumagalhaes", GitHubRepository: "https://github.com/1cadumagalhaes/cpa-plugin-ollama-cloud"}
		r.Capabilities.QuotaProvider = true
		r.Capabilities.AuthProvider = true
		r.Capabilities.ModelProvider = true
		r.Capabilities.Executor = true
		// "both": serve the configured static catalog and auth-bound models.
		r.Capabilities.ExecutorModelScope = string(pluginapi.ExecutorModelScopeStatic)
		r.Capabilities.ExecutorInputFormats = []string{"chat-completions"}
		r.Capabilities.ExecutorOutputFormats = []string{"chat-completions"}
		return envelope(r, nil)
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		return envelope(struct{}{}, nil)
	case pluginabi.MethodAuthIdentifier:
		return authIdentifier()
	case pluginabi.MethodAuthParse:
		return authParse(raw)
	case pluginabi.MethodAuthLoginStart:
		return authStart(raw)
	case pluginabi.MethodAuthLoginPoll:
		return authPoll(raw)
	case pluginabi.MethodAuthRefresh:
		return authRefresh(raw)
	case pluginabi.MethodModelStatic:
		return modelStatic(raw)
	case pluginabi.MethodModelForAuth:
		return modelForAuth(raw)
	case pluginabi.MethodExecutorIdentifier:
		return envelope(map[string]string{"identifier": providerID}, nil)
	case pluginabi.MethodExecutorExecute:
		return execute(raw)
	case pluginabi.MethodExecutorExecuteStream:
		return executeStream(raw)
	case pluginabi.MethodExecutorCountTokens:
		return nil, &pluginError{Code: pluginabi.ErrorCodeNotImplemented, Message: "count_tokens is not supported by the Ollama Cloud executor", Status: http.StatusNotImplemented}
	case pluginabi.MethodExecutorHTTPRequest:
		return nil, &pluginError{Code: pluginabi.ErrorCodeNotImplemented, Message: "executor.http_request is not implemented by the Ollama Cloud plugin", Status: http.StatusNotImplemented}
	case pluginabi.MethodQuotaIdentifier:
		return envelope(map[string]string{"identifier": providerID}, nil)
	case pluginabi.MethodQuotaDescribe:
		return envelope(pluginapi.QuotaDescribeResponse{SupportedProviders: []string{providerID, pluginID, compatibleProviderID}, DisplayName: "Ollama Cloud", SupportsReset: false}, nil)
	case pluginabi.MethodQuotaFetch:
		return fetch(raw)
	case pluginabi.MethodQuotaReset:
		return envelope(pluginapi.QuotaResetResponse{Success: false, Message: "Ollama Cloud quota cannot be reset by this plugin"}, nil)
	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

type fetchReq struct{ pluginapi.QuotaFetchRequest }
type apiBalance struct {
	Included struct {
		Session quotaWindow `json:"session"`
		Weekly  quotaWindow `json:"weekly"`
	} `json:"included"`
	Purchased struct {
		BalanceUSD float64 `json:"balance_usd"`
	} `json:"purchased"`
}
type quotaWindow struct {
	RemainingPercent float64 `json:"remaining_percent"`
	ResetsAt         string  `json:"resets_at"`
}
type usageSummary struct {
	Range       string                     `json:"range"`
	Scope       string                     `json:"scope"`
	Granularity string                     `json:"granularity"`
	From        string                     `json:"from"`
	Until       string                     `json:"until"`
	Series      map[string]json.RawMessage `json:"-"`
}

func parseUsage(raw []byte) (usageSummary, error) {
	var u usageSummary
	if err := json.Unmarshal(raw, &u); err != nil {
		return u, err
	}
	if u.Range == "" || u.Granularity == "" {
		return u, fmt.Errorf("usage response missing range or granularity")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return u, err
	}
	delete(fields, "range")
	delete(fields, "scope")
	delete(fields, "granularity")
	delete(fields, "from")
	delete(fields, "until")
	u.Series = fields
	return u, nil
}
func fetch(raw []byte) ([]byte, error) {
	var req fetchReq
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	c := current()
	key := strings.TrimSpace(c.APIKey)
	if key == "" {
		return nil, fmt.Errorf("plugin config api_key is required")
	}
	client := req.HTTPClient
	if client == nil {
		// Credencial de api-key não recebe host client; a chamada é nossa.
		client = localClient{}
	}
	balanceBody, err := getJSON(client, baseURL+"/api/balance", key, c.UserAgent)
	if err != nil {
		return nil, err
	}
	var b apiBalance
	if err = json.Unmarshal(balanceBody, &b); err != nil {
		return nil, fmt.Errorf("parse Ollama balance: %w", err)
	}
	usageBody, err := getJSON(client, baseURL+"/api/usage?range=30d", key, c.UserAgent)
	if err != nil {
		return nil, err
	}
	u, err := parseUsage(usageBody)
	if err != nil {
		return nil, fmt.Errorf("parse Ollama usage: %w", err)
	}
	groups := []pluginapi.QuotaGroup{{DisplayName: "Included", Buckets: []pluginapi.QuotaBucket{windowBucket("session", b.Included.Session), windowBucket("weekly", b.Included.Weekly)}}, {DisplayName: "Purchased", Buckets: []pluginapi.QuotaBucket{{Window: "balance", RemainingFraction: 1, Description: fmt.Sprintf("$%.2f purchased balance", b.Purchased.BalanceUSD)}}}}
	for i := range groups {
		for j := range groups[i].Buckets {
			groups[i].Buckets[j].Description += fmt.Sprintf("; usage range %s (%s, %s to %s)", u.Range, u.Granularity, u.From, u.Until)
		}
	}
	return envelope(pluginapi.QuotaFetchResponse{Groups: groups}, nil)
}
func windowBucket(name string, w quotaWindow) pluginapi.QuotaBucket {
	return pluginapi.QuotaBucket{Window: name, RemainingFraction: w.RemainingPercent / 100, ResetTime: w.ResetsAt, Description: fmt.Sprintf("%.1f%% remaining", w.RemainingPercent)}
}

type localClient struct{}

func (localClient) Do(ctx context.Context, r pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, nil)
	if err != nil {
		return pluginapi.HTTPResponse{}, err
	}
	for k, vs := range r.Headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return pluginapi.HTTPResponse{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return pluginapi.HTTPResponse{}, err
	}
	return pluginapi.HTTPResponse{StatusCode: resp.StatusCode, Body: body}, nil
}

// DoStream não é usado: quota é request/resposta simples.
func (localClient) DoStream(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPStreamResponse, error) {
	return pluginapi.HTTPStreamResponse{}, fmt.Errorf("streaming não suportado")
}

func getJSON(client pluginapi.HostHTTPClient, url, key, ua string) ([]byte, error) {
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+key)
	headers.Set("Accept", "application/json")
	headers.Set("User-Agent", ua)
	resp, err := client.Do(context.Background(), pluginapi.HTTPRequest{Method: http.MethodGet, URL: url, Headers: headers})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Ollama API returned HTTP %d", resp.StatusCode)
	}
	if !json.Valid(resp.Body) {
		return nil, fmt.Errorf("Ollama API returned invalid JSON")
	}
	return resp.Body, nil
}

func envelope(v any, e error) ([]byte, error) {
	m := map[string]any{"ok": e == nil}
	if e != nil {
		m["error"] = map[string]any{"code": "plugin_error", "message": e.Error()}
	} else {
		m["result"] = v
	}
	return json.Marshal(m)
}
func writeResult(out *C.cliproxy_buffer, b []byte) C.int {
	if out == nil {
		return 1
	}
	p := C.CBytes(b)
	out.ptr = p
	out.len = C.size_t(len(b))
	return 0
}
func writeError(out *C.cliproxy_buffer, code, msg string) C.int {
	b, _ := json.Marshal(map[string]any{"ok": false, "error": map[string]string{"code": code, "message": msg}})
	return writeResult(out, b)
}
