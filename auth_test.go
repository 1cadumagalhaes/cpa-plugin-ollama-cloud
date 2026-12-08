package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestMeRequestShape(t *testing.T) {
	request := meRequest("https://ollama.test", "sk-key", "ua/1")
	if request.Method != http.MethodPost {
		t.Fatalf("method=%q, want POST", request.Method)
	}
	if request.URL != "https://ollama.test/api/me" {
		t.Fatalf("url=%q", request.URL)
	}
	if got := request.Headers.Get("Authorization"); got != "Bearer sk-key" {
		t.Fatalf("Authorization=%q", got)
	}
	if got := request.Headers.Get("Accept"); got != "application/json" {
		t.Fatalf("Accept=%q", got)
	}
	if got := request.Headers.Get("User-Agent"); got != "ua/1" {
		t.Fatalf("User-Agent=%q", got)
	}
	if len(request.Body) != 0 {
		t.Fatalf("validation must not send a body, got %q", request.Body)
	}
}

func TestValidateAPIKeySendsBearerToMe(t *testing.T) {
	client := &fakeClient{responses: []pluginapi.HTTPResponse{{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"email":"someone@example.test","plan":"pro"}`),
	}}}
	label, err := validateAPIKey(client, "https://ollama.test", "sk-key", "ua/1")
	if err != nil {
		t.Fatalf("validateAPIKey: %v", err)
	}
	if len(client.calls) != 1 {
		t.Fatalf("calls=%d, want 1", len(client.calls))
	}
	call := client.calls[0]
	if call.Method != http.MethodPost || call.URL != "https://ollama.test/api/me" {
		t.Fatalf("unexpected call: %s %s", call.Method, call.URL)
	}
	if got := call.Headers.Get("Authorization"); got != "Bearer sk-key" {
		t.Fatalf("Authorization=%q, want the key as a bearer token", got)
	}
	if !strings.Contains(label, "someone@example.test") {
		t.Fatalf("label=%q, want the identity from /api/me", label)
	}
}

func TestValidateAPIKeyStatusHandling(t *testing.T) {
	cases := []struct {
		name     string
		response pluginapi.HTTPResponse
		wantErr  string
	}{
		{name: "unauthorized", response: pluginapi.HTTPResponse{StatusCode: http.StatusUnauthorized}, wantErr: "rejected the API key"},
		{name: "forbidden", response: pluginapi.HTTPResponse{StatusCode: http.StatusForbidden}, wantErr: "rejected the API key"},
		{name: "server error", response: pluginapi.HTTPResponse{StatusCode: http.StatusBadGateway}, wantErr: "returned HTTP 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeClient{responses: []pluginapi.HTTPResponse{tc.response}}
			if _, err := validateAPIKey(client, "https://ollama.test", "sk-key", ""); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err=%v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateAPIKeyTransportFailure(t *testing.T) {
	client := &fakeClient{err: errors.New("dial tcp: connection refused")}
	_, err := validateAPIKey(client, "https://ollama.test", "sk-key", "")
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err=%v, want the transport error", err)
	}
	if isRejectedKeyError(err) {
		t.Fatal("a transport failure must not be treated as a rejected key")
	}
}

func TestAuthIdentifier(t *testing.T) {
	raw, err := authIdentifier()
	if err != nil {
		t.Fatalf("authIdentifier: %v", err)
	}
	parsed := parseEnvelope(t, raw)
	var result struct {
		Identifier string `json:"identifier"`
	}
	if err := json.Unmarshal(parsed.Result, &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Identifier != providerID {
		t.Fatalf("identifier=%q, want %q", result.Identifier, providerID)
	}
}

func TestAuthLoginStartStoresProvidedKey(t *testing.T) {
	setConfig(t, config{})
	request, err := json.Marshal(pluginapi.AuthLoginStartRequest{
		Provider: providerID,
		Metadata: map[string]any{"api_key": "  sk-from-query  "},
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	raw, err := authStart(request)
	if err != nil {
		t.Fatalf("authStart: %v", err)
	}
	parsed := parseEnvelope(t, raw)
	if !parsed.OK {
		t.Fatalf("ok=false: %s", raw)
	}
	var response struct {
		Provider  string         `json:"Provider"`
		URL       string         `json:"URL"`
		State     string         `json:"State"`
		ExpiresAt time.Time      `json:"ExpiresAt"`
		Metadata  map[string]any `json:"Metadata"`
	}
	if err := json.Unmarshal(parsed.Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Provider != providerID {
		t.Fatalf("Provider=%q", response.Provider)
	}
	if response.URL != keysPageURL {
		t.Fatalf("URL=%q, want the API key page", response.URL)
	}
	if !strings.HasPrefix(response.State, loginStatePrefix) || len(response.State) <= len(loginStatePrefix) {
		t.Fatalf("State=%q, want the %q prefix", response.State, loginStatePrefix)
	}
	for _, r := range response.State {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' && r != '_' && r != '.' {
			t.Fatalf("State=%q contains r=%q, which the host rejects", response.State, r)
		}
	}
	if !response.ExpiresAt.After(time.Now()) {
		t.Fatalf("ExpiresAt=%v, want a future deadline", response.ExpiresAt)
	}
	if got := response.Metadata["api_key"]; got != "sk-from-query" {
		t.Fatalf("Metadata[api_key]=%v, want the trimmed key replayed to auth.login.poll", got)
	}
	if strings.Contains(response.URL, "sk-from-query") {
		t.Fatal("the key must never appear in the login URL")
	}
}

func TestAuthLoginStartFallsBackToConfigKey(t *testing.T) {
	setConfig(t, config{APIKey: "sk-config"})
	raw, err := authStart(nil)
	if err != nil {
		t.Fatalf("authStart: %v", err)
	}
	var response struct {
		Metadata map[string]any `json:"Metadata"`
	}
	if err := json.Unmarshal(parseEnvelope(t, raw).Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got := response.Metadata["api_key"]; got != "sk-config" {
		t.Fatalf("Metadata[api_key]=%v, want the configured key", got)
	}
}

func TestAuthLoginStartWithoutKeyOmitsMetadata(t *testing.T) {
	setConfig(t, config{APIKey: ""})
	raw, err := authStart(nil)
	if err != nil {
		t.Fatalf("authStart: %v", err)
	}
	var response struct {
		Metadata map[string]any `json:"Metadata"`
	}
	if err := json.Unmarshal(parseEnvelope(t, raw).Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Metadata != nil {
		t.Fatalf("Metadata=%v, want nil when no key was supplied", response.Metadata)
	}
}

func TestAuthLoginPollSuccess(t *testing.T) {
	setConfig(t, config{})
	client := &fakeClient{responses: []pluginapi.HTTPResponse{{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"name":"cadumagalhaes"}`),
	}}}
	request, err := json.Marshal(pluginapi.AuthLoginPollRequest{
		Provider: providerID,
		State:    "ollama-cloud-deadbeef",
		Metadata: map[string]any{"api_key": "sk-key"},
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	raw, err := authPollWithClient(request, client)
	if err != nil {
		t.Fatalf("authPoll: %v", err)
	}
	parsed := parseEnvelope(t, raw)
	if !parsed.OK {
		t.Fatalf("ok=false: %s", raw)
	}
	var response struct {
		Status  string `json:"Status"`
		Message string `json:"Message"`
		Auth    struct {
			Provider    string `json:"Provider"`
			ID          string `json:"ID"`
			FileName    string `json:"FileName"`
			Label       string `json:"Label"`
			StorageJSON []byte `json:"StorageJSON"`
		} `json:"Auth"`
	}
	if err := json.Unmarshal(parsed.Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Status != string(pluginapi.AuthLoginStatusSuccess) {
		t.Fatalf("Status=%q, want success", response.Status)
	}
	if response.Auth.Provider != providerID {
		t.Fatalf("Provider=%q", response.Auth.Provider)
	}
	if response.Auth.ID != credentialID("sk-key") {
		t.Fatalf("ID=%q, want the key-derived id %q", response.Auth.ID, credentialID("sk-key"))
	}
	if response.Auth.FileName != response.Auth.ID+".json" {
		t.Fatalf("FileName=%q, want <ID>.json", response.Auth.FileName)
	}
	if !strings.Contains(response.Auth.Label, "cadumagalhaes") {
		t.Fatalf("Label=%q, want the identity from /api/me", response.Auth.Label)
	}
	var storage authStorage
	if err := json.Unmarshal(response.Auth.StorageJSON, &storage); err != nil {
		t.Fatalf("decode StorageJSON: %v", err)
	}
	if storage.APIKey != "sk-key" || storage.Type != providerID {
		t.Fatalf("unexpected storage: %+v", storage)
	}
	if len(client.calls) != 1 || client.calls[0].URL != baseURL+mePath {
		t.Fatalf("unexpected validation call: %+v", client.calls)
	}
}

func TestAuthLoginPollUsesConfiguredBaseURL(t *testing.T) {
	setConfig(t, config{BaseURL: "https://ollama.example.test/"})
	client := &fakeClient{}
	request, err := json.Marshal(pluginapi.AuthLoginPollRequest{Metadata: map[string]any{"api_key": "sk-key"}})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if _, err := authPollWithClient(request, client); err != nil {
		t.Fatalf("authPoll: %v", err)
	}
	if len(client.calls) != 1 || client.calls[0].URL != "https://ollama.example.test/api/me" {
		t.Fatalf("unexpected call: %+v", client.calls)
	}
}

func TestAuthLoginPollWithoutKeyReportsErrorStatus(t *testing.T) {
	setConfig(t, config{APIKey: ""})
	raw, err := authPollWithClient(nil, &fakeClient{})
	if err != nil {
		t.Fatalf("authPoll must answer with a status, not a transport error: %v", err)
	}
	var response struct {
		Status  string `json:"Status"`
		Message string `json:"Message"`
	}
	if err := json.Unmarshal(parseEnvelope(t, raw).Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Status != string(pluginapi.AuthLoginStatusError) {
		t.Fatalf("Status=%q, want error", response.Status)
	}
	if !strings.Contains(response.Message, "api_key") {
		t.Fatalf("Message=%q, want it to tell the user how to supply the key", response.Message)
	}
}

func TestAuthLoginPollWithRejectedKey(t *testing.T) {
	setConfig(t, config{})
	client := &fakeClient{responses: []pluginapi.HTTPResponse{{StatusCode: http.StatusUnauthorized}}}
	request, err := json.Marshal(pluginapi.AuthLoginPollRequest{Metadata: map[string]any{"api_key": "sk-bad"}})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	raw, err := authPollWithClient(request, client)
	if err != nil {
		t.Fatalf("authPoll: %v", err)
	}
	var response struct {
		Status  string `json:"Status"`
		Message string `json:"Message"`
	}
	if err := json.Unmarshal(parseEnvelope(t, raw).Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Status != string(pluginapi.AuthLoginStatusError) || !strings.Contains(response.Message, "rejected") {
		t.Fatalf("unexpected response: %+v", response)
	}
}

func TestAuthParse(t *testing.T) {
	cases := []struct {
		name        string
		rawJSON     string
		fileName    string
		wantHandled bool
	}{
		{name: "storage shape", rawJSON: `{"type":"ollama-cloud","api_key":"sk-key"}`, fileName: "ollama-cloud-abc.json", wantHandled: true},
		{name: "plugin id type", rawJSON: `{"type":"ollama-cloud-quota","api_key":"sk-key"}`, fileName: "mine.json", wantHandled: true},
		{name: "minimal", rawJSON: `{"api_key":"sk-key"}`, wantHandled: true},
		{name: "other provider", rawJSON: `{"type":"openai","api_key":"sk-key"}`, wantHandled: false},
		{name: "no key", rawJSON: `{"type":"ollama-cloud"}`, wantHandled: false},
		{name: "not json", rawJSON: `sk-key`, wantHandled: false},
		{name: "empty", rawJSON: ``, wantHandled: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request, err := json.Marshal(pluginapi.AuthParseRequest{
				Provider: providerID,
				FileName: tc.fileName,
				RawJSON:  []byte(tc.rawJSON),
			})
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			raw, err := authParse(request)
			if err != nil {
				t.Fatalf("authParse: %v", err)
			}
			var response struct {
				Handled bool `json:"Handled"`
				Auth    struct {
					Provider    string `json:"Provider"`
					ID          string `json:"ID"`
					FileName    string `json:"FileName"`
					StorageJSON []byte `json:"StorageJSON"`
				} `json:"Auth"`
			}
			if err := json.Unmarshal(parseEnvelope(t, raw).Result, &response); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if response.Handled != tc.wantHandled {
				t.Fatalf("Handled=%v, want %v", response.Handled, tc.wantHandled)
			}
			if !tc.wantHandled {
				return
			}
			if response.Auth.Provider != providerID {
				t.Fatalf("Provider=%q", response.Auth.Provider)
			}
			if tc.fileName != "" && response.Auth.FileName != tc.fileName {
				t.Fatalf("FileName=%q, want the source file name %q", response.Auth.FileName, tc.fileName)
			}
			if tc.fileName == "" && response.Auth.FileName != response.Auth.ID+".json" {
				t.Fatalf("FileName=%q, want <ID>.json", response.Auth.FileName)
			}
			var storage authStorage
			if err := json.Unmarshal(response.Auth.StorageJSON, &storage); err != nil {
				t.Fatalf("decode StorageJSON: %v", err)
			}
			if storage.APIKey != "sk-key" {
				t.Fatalf("StorageJSON has no key: %+v", storage)
			}
		})
	}
}

func TestAuthRefreshValidatesAndReturnsKey(t *testing.T) {
	setConfig(t, config{})
	client := &fakeClient{responses: []pluginapi.HTTPResponse{{StatusCode: http.StatusOK, Body: []byte(`{}`)}}}
	request, err := json.Marshal(pluginapi.AuthRefreshRequest{
		AuthID:      "ollama-cloud-abc",
		StorageJSON: []byte(`{"type":"ollama-cloud","api_key":"sk-key"}`),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	raw, err := authRefreshWithClient(request, client)
	if err != nil {
		t.Fatalf("authRefresh: %v", err)
	}
	var response struct {
		Auth struct {
			Provider    string `json:"Provider"`
			ID          string `json:"ID"`
			StorageJSON []byte `json:"StorageJSON"`
		} `json:"Auth"`
		NextRefreshAfter time.Time `json:"NextRefreshAfter"`
	}
	if err := json.Unmarshal(parseEnvelope(t, raw).Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Auth.ID != "ollama-cloud-abc" || response.Auth.Provider != providerID {
		t.Fatalf("unexpected auth: %+v", response.Auth)
	}
	var storage authStorage
	if err := json.Unmarshal(response.Auth.StorageJSON, &storage); err != nil {
		t.Fatalf("decode StorageJSON: %v", err)
	}
	if storage.APIKey != "sk-key" {
		t.Fatalf("refresh dropped the key: %+v", storage)
	}
	if !response.NextRefreshAfter.IsZero() {
		t.Fatalf("NextRefreshAfter=%v, want zero so the host keeps its own deadline", response.NextRefreshAfter)
	}
	if len(client.calls) != 1 || !strings.EqualFold(client.calls[0].Headers.Get("Authorization"), "Bearer sk-key") {
		t.Fatalf("unexpected validation call: %+v", client.calls)
	}
}

func TestAuthRefreshRejectedKeyIsAnError(t *testing.T) {
	setConfig(t, config{})
	client := &fakeClient{responses: []pluginapi.HTTPResponse{{StatusCode: http.StatusUnauthorized}}}
	request, err := json.Marshal(pluginapi.AuthRefreshRequest{
		AuthID:      "ollama-cloud-abc",
		StorageJSON: []byte(`{"api_key":"sk-bad"}`),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	_, err = authRefreshWithClient(request, client)
	if err == nil {
		t.Fatal("a rejected key must surface as an error")
	}
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) {
		t.Fatalf("err=%T, want *pluginError", err)
	}
	if pluginErr.Code != "invalid_api_key" || pluginErr.Status != http.StatusUnauthorized {
		t.Fatalf("unexpected error: %+v", pluginErr)
	}
}

func TestAuthRefreshTransportFailureKeepsCredential(t *testing.T) {
	setConfig(t, config{})
	client := &fakeClient{err: errors.New("dial tcp: i/o timeout")}
	request, err := json.Marshal(pluginapi.AuthRefreshRequest{
		AuthID:      "ollama-cloud-abc",
		StorageJSON: []byte(`{"api_key":"sk-key"}`),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	raw, err := authRefreshWithClient(request, client)
	if err != nil {
		t.Fatalf("authRefresh must not fail the credential when the network is down: %v", err)
	}
	parsed := parseEnvelope(t, raw)
	if !parsed.OK {
		t.Fatalf("ok=false: %s", raw)
	}
	var response struct {
		Auth struct {
			StorageJSON []byte `json:"StorageJSON"`
		} `json:"Auth"`
	}
	if err := json.Unmarshal(parsed.Result, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(response.Auth.StorageJSON) != 0 {
		t.Fatalf("expected an empty Auth so the host keeps the stored record, got %s", response.Auth.StorageJSON)
	}
}

func TestAuthRefreshWithoutKeyFails(t *testing.T) {
	setConfig(t, config{APIKey: ""})
	request, err := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: "ollama-cloud-abc"})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if _, err := authRefreshWithClient(request, &fakeClient{}); err == nil {
		t.Fatal("a record without a key must fail the refresh")
	}
}

func TestCredentialIDIsStableAndHidesTheKey(t *testing.T) {
	first := credentialID("sk-secret")
	second := credentialID("sk-secret")
	if first != second {
		t.Fatalf("credentialID is not stable: %q != %q", first, second)
	}
	if first == credentialID("sk-other") {
		t.Fatal("different keys must yield different ids")
	}
	if strings.Contains(first, "sk-secret") {
		t.Fatalf("credentialID leaks the key: %q", first)
	}
	if !strings.HasPrefix(first, providerID+"-") {
		t.Fatalf("credentialID=%q, want the provider prefix", first)
	}
}
