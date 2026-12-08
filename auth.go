package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	// keysPageURL is where a user creates or copies an Ollama Cloud API key.
	// Ollama publishes no OAuth authorization server, no device endpoint and no
	// dynamic client registration for third parties, so the login flow is
	// "paste a key, then the plugin validates it against GET /api/me".
	keysPageURL = "https://ollama.com/settings/keys"
	// mePath validates a key and returns the account it belongs to.
	mePath = "/api/me"
	// apiKeyMetadataKey is the login/poll metadata field carrying the key.
	apiKeyMetadataKey = "api_key"
	// defaultAuthLabel is the credential label used when /api/me returns no identity.
	defaultAuthLabel = "Ollama Cloud"
	// loginStatePrefix keeps the generated state inside the host's accepted
	// OAuth state alphabet ([A-Za-z0-9-_.]) and recognisable in host logs.
	loginStatePrefix = "ollama-cloud-"
	// loginStateTTL bounds how long a start response may be polled.
	loginStateTTL = 15 * time.Minute
)

type authStorage struct {
	Type   string `json:"type,omitempty"`
	APIKey string `json:"api_key,omitempty"`
}

// apiKeyFromMetadata reads the key the management client passed as query
// parameters to the plugin auth-url endpoint. Repeated query parameters arrive
// as []string in-process and as []any after the JSON round trip.
func apiKeyFromMetadata(metadata map[string]any) string {
	if len(metadata) == 0 {
		return ""
	}
	raw, ok := metadata[apiKeyMetadataKey]
	if !ok {
		return ""
	}
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case []string:
		for _, item := range value {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				return trimmed
			}
		}
	case []any:
		for _, item := range value {
			if text, okText := item.(string); okText {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

// apiKeyFromStorage reads the key from an auth record's StorageJSON.
func apiKeyFromStorage(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var doc struct {
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	return strings.TrimSpace(doc.APIKey)
}

// newLoginState generates an opaque, single-use login state.
func newLoginState() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return loginStatePrefix + hex.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	}
	return loginStatePrefix + hex.EncodeToString(buf[:])
}

// credentialID derives a stable credential id from the key, so re-authenticating
// the same key updates one auth record instead of creating duplicates. The hash
// is truncated and never contains key material.
func credentialID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return providerID + "-" + hex.EncodeToString(sum[:])[:12]
}

func authStorageJSON(key string) []byte {
	raw, err := json.Marshal(authStorage{Type: providerID, APIKey: key})
	if err != nil {
		return nil
	}
	return raw
}

// buildAuthData turns a validated key into the auth record the host persists.
func buildAuthData(key, label, id, fileName string) pluginapi.AuthData {
	if strings.TrimSpace(id) == "" {
		id = credentialID(key)
	}
	if strings.TrimSpace(fileName) == "" {
		fileName = id + ".json"
	}
	return pluginapi.AuthData{
		Provider:    providerID,
		ID:          id,
		FileName:    fileName,
		Label:       firstNonEmpty(label, defaultAuthLabel),
		StorageJSON: authStorageJSON(key),
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// meRequest valida a key com POST {base}/api/me — a API responde 405 em GET.
func meRequest(base, key, userAgent string) pluginapi.HTTPRequest {
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+key)
	headers.Set("Accept", "application/json")
	if strings.TrimSpace(userAgent) != "" {
		headers.Set("User-Agent", userAgent)
	}
	return pluginapi.HTTPRequest{Method: http.MethodPost, URL: base + mePath, Headers: headers}
}

// identityLabel extracts a human label from the /api/me body. The response shape
// is not part of any published contract, so every field is optional and a body
// that cannot be understood simply yields no label.
func identityLabel(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var doc struct {
		Name  string `json:"name"`
		Email string `json:"email"`
		Plan  string `json:"plan"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return ""
	}
	if identity := firstNonEmpty(doc.Email, doc.Name); identity != "" {
		return fmt.Sprintf("%s (%s)", defaultAuthLabel, identity)
	}
	if plan := strings.TrimSpace(doc.Plan); plan != "" {
		return fmt.Sprintf("%s (%s)", defaultAuthLabel, plan)
	}
	return ""
}

// validateAPIKey checks a key against GET /api/me and returns an optional label.
func validateAPIKey(client pluginapi.HostHTTPClient, base, key, userAgent string) (string, error) {
	if client == nil {
		client = directClient{}
	}
	response, err := client.Do(context.Background(), meRequest(base, key, userAgent))
	if err != nil {
		return "", fmt.Errorf("GET %s%s: %w", base, mePath, err)
	}
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		return identityLabel(response.Body), nil
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("Ollama Cloud rejected the API key (HTTP %d)", response.StatusCode)
	default:
		return "", fmt.Errorf("Ollama Cloud key validation returned HTTP %d", response.StatusCode)
	}
}

// authIdentifier answers auth.identifier.
func authIdentifier() ([]byte, error) {
	return envelope(map[string]string{"identifier": providerID}, nil)
}

// authStart answers auth.login.start. Ollama has no browser authorization flow,
// so the response points at the API key page and stashes the key (when one was
// supplied) for the matching poll. The key never enters the URL or the state.
func authStart(raw []byte) ([]byte, error) {
	var request pluginapi.AuthLoginStartRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
	}
	c := current()
	key := firstNonEmpty(apiKeyFromMetadata(request.Metadata), c.APIKey)
	response := pluginapi.AuthLoginStartResponse{
		Provider:  providerID,
		URL:       keysPageURL,
		State:     newLoginState(),
		ExpiresAt: time.Now().UTC().Add(loginStateTTL),
	}
	if key != "" {
		// The host replays this metadata to every auth.login.poll for the state
		// and never returns it to the client.
		response.Metadata = map[string]any{apiKeyMetadataKey: key}
	}
	return envelope(response, nil)
}

// authPoll answers auth.login.poll by validating the key against GET /api/me.
func authPoll(raw []byte) ([]byte, error) {
	return authPollWithClient(raw, nil)
}

// authPollWithClient runs one poll. The injected client is a test seam: dispatch
// passes nil and the host never serializes HTTPClient, so real polls use
// directClient.
func authPollWithClient(raw []byte, client pluginapi.HostHTTPClient) ([]byte, error) {
	var request pluginapi.AuthLoginPollRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
	}
	c := current()
	key := firstNonEmpty(apiKeyFromMetadata(request.Metadata), c.APIKey)
	if key == "" {
		return envelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: "no Ollama Cloud API key supplied: call GET /v0/management/" + providerID + "-auth-url?api_key=<key> to start the login, or set plugins.configs." + pluginID + ".api_key",
		}, nil)
	}
	label, err := validateAPIKey(injectedClient(request.HTTPClient, client), c.effectiveBaseURL(), key, c.UserAgent)
	if err != nil {
		return envelope(pluginapi.AuthLoginPollResponse{
			Status:  pluginapi.AuthLoginStatusError,
			Message: err.Error(),
		}, nil)
	}
	return envelope(pluginapi.AuthLoginPollResponse{
		Status:  pluginapi.AuthLoginStatusSuccess,
		Message: "Ollama Cloud API key validated",
		Auth:    buildAuthData(key, label, "", ""),
	}, nil)
}

// authParse answers auth.parse for an API key auth file. It is offline on
// purpose: the host calls it while loading auth files, and an unvalidated key
// must not turn into a failed auth file. Only files that carry the key and do
// not claim to belong to another provider are handled.
func authParse(raw []byte) ([]byte, error) {
	var request pluginapi.AuthParseRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
	}
	var doc struct {
		Type string `json:"type"`
		Key  string `json:"api_key"`
	}
	if len(request.RawJSON) == 0 || json.Unmarshal(request.RawJSON, &doc) != nil {
		return envelope(pluginapi.AuthParseResponse{Handled: false}, nil)
	}
	if declared := strings.ToLower(strings.TrimSpace(doc.Type)); declared != "" && declared != providerID && declared != pluginID {
		return envelope(pluginapi.AuthParseResponse{Handled: false}, nil)
	}
	key := strings.TrimSpace(doc.Key)
	if key == "" {
		return envelope(pluginapi.AuthParseResponse{Handled: false}, nil)
	}
	return envelope(pluginapi.AuthParseResponse{
		Handled: true,
		Auth:    buildAuthData(key, "", "", request.FileName),
	}, nil)
}

// authRefresh answers auth.refresh. An Ollama Cloud API key never expires, so a
// refresh re-validates it and is otherwise a no-op: NextRefreshAfter stays zero,
// which makes the host keep the record's existing refresh deadline (no periodic
// traffic). A rejected key returns an error so the host marks it invalid; a
// transient upstream failure returns the unchanged record instead of disabling a
// credential that may still work.
func authRefresh(raw []byte) ([]byte, error) {
	return authRefreshWithClient(raw, nil)
}

// authRefreshWithClient runs one refresh. The injected client is a test seam.
func authRefreshWithClient(raw []byte, client pluginapi.HostHTTPClient) ([]byte, error) {
	var request pluginapi.AuthRefreshRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
	}
	c := current()
	key := firstNonEmpty(apiKeyFromStorage(request.StorageJSON), apiKeyFromMetadata(request.Metadata), c.APIKey)
	if key == "" {
		return nil, &pluginError{
			Code:    "invalid_api_key",
			Message: "auth record " + request.AuthID + " has no Ollama Cloud api_key",
			Status:  http.StatusUnauthorized,
		}
	}
	label, err := validateAPIKey(injectedClient(request.HTTPClient, client), c.effectiveBaseURL(), key, c.UserAgent)
	if err != nil {
		if isRejectedKeyError(err) {
			return nil, &pluginError{
				Code:    "invalid_api_key",
				Message: err.Error(),
				Status:  http.StatusUnauthorized,
			}
		}
		// Upstream unreachable: keep the credential as it is.
		return envelope(pluginapi.AuthRefreshResponse{}, nil)
	}
	auth := pluginapi.AuthData{
		Provider:    providerID,
		ID:          strings.TrimSpace(request.AuthID),
		Label:       firstNonEmpty(label, defaultAuthLabel),
		StorageJSON: authStorageJSON(key),
	}
	return envelope(pluginapi.AuthRefreshResponse{Auth: auth}, nil)
}

// isRejectedKeyError reports whether a validation failure means the key itself
// is invalid, as opposed to the validation endpoint being unreachable.
func isRejectedKeyError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "rejected the API key")
}

// pollClient returns the host transport when the host supplied one, and a direct
// client otherwise. Out-of-process plugins never receive HTTPClient over the RPC
// envelope, so the direct client is the normal path.
func pollClient(client pluginapi.HostHTTPClient) pluginapi.HostHTTPClient {
	if client != nil {
		return client
	}
	return directClient{}
}

// injectedClient prefers the test seam over the request's own client.
func injectedClient(requestClient, injected pluginapi.HostHTTPClient) pluginapi.HostHTTPClient {
	if injected != nil {
		return injected
	}
	return pollClient(requestClient)
}
