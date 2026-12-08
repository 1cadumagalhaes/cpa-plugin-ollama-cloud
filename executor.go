package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	// chatPath is Ollama Cloud's OpenAI-compatible chat endpoint.
	chatPath = "/v1/chat/completions"
	// executorTimeout bounds one complete executor call. Streaming responses are
	// relayed after the upstream body ends, so this also bounds a whole stream.
	executorTimeout = 10 * time.Minute
	// streamReadBuffer is the upstream read size for the direct client.
	streamReadBuffer = 32 * 1024
	// maxSSEFrameBytes caps how much buffered upstream data may accumulate while
	// no SSE frame separator is found, so a non-SSE body cannot grow unbounded.
	maxSSEFrameBytes = 4 << 20
	// errorBodySnippet caps upstream error bodies echoed into plugin errors.
	errorBodySnippet = 300
)

// executorRequest is the executor.execute / executor.execute_stream request.
// Fields mirror pluginapi.ExecutorRequest as it arrives over the RPC envelope:
// the host marshals exported field names, and HTTPClient is never serialized
// (json:"-"), so a plugin process can only reach the network directly.
type executorRequest struct {
	AuthID          string
	AuthProvider    string
	Model           string
	Format          string
	Stream          bool
	Alt             string
	Headers         http.Header
	OriginalRequest []byte
	Payload         []byte
	Metadata        map[string]any
	StorageJSON     []byte
	AuthMetadata    map[string]any
	AuthAttributes  map[string]string
	// StreamID and HostCallbackID are set by the host for the async stream bridge.
	StreamID       string `json:"stream_id,omitempty"`
	HostCallbackID string `json:"host_callback_id,omitempty"`
	// HTTPClient is a test seam; the host never sends it.
	HTTPClient pluginapi.HostHTTPClient `json:"-"`
}

// executorStreamResult is the executor.execute_stream result envelope. Chunks
// are returned inline, exactly like the sdk examples: the host delivers them in
// order once the call returns.
type executorStreamResult struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

func decodeExecutorRequest(raw []byte) (executorRequest, error) {
	var request executorRequest
	if len(raw) == 0 {
		return request, fmt.Errorf("empty request")
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return request, err
	}
	return request, nil
}

// apiKeyForExecutor resolves the key for one execution: the selected auth record
// first, then the plugin configuration. Both existing installations (config key
// with an openai-compatibility credential) and API-key logins work.
func apiKeyForExecutor(request executorRequest) string {
	return firstNonEmpty(
		apiKeyFromStorage(request.StorageJSON),
		apiKeyFromMetadata(request.AuthMetadata),
		current().APIKey,
	)
}

// acceptsChatFormat reports whether the request/response protocol handed over by
// the host is chat-completions. The host translates every other client protocol
// into chat-completions before calling an executor that declares only that
// format, so anything else is a routing mistake worth failing loudly.
func acceptsChatFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "openai", "chat-completions", "chat_completions", "openai-chat-completions":
		return true
	}
	return false
}

// payloadModel returns the model named in the chat payload, falling back to the
// model field of the executor request.
func payloadModel(payload []byte, fallback string) string {
	var doc struct {
		Model string `json:"model"`
	}
	if len(payload) > 0 && json.Unmarshal(payload, &doc) == nil {
		if model := strings.TrimSpace(doc.Model); model != "" {
			return model
		}
	}
	return strings.TrimSpace(fallback)
}

// translateChatPayload rewrites the model name and the stream flag of an
// OpenAI-compatible chat payload. Every other field is preserved verbatim
// (raw messages, so no number or nesting detail is re-encoded from a float64).
func translateChatPayload(payload []byte, upstreamModel string, stream bool) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil, fmt.Errorf("chat payload is not valid JSON: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("chat payload is not a JSON object")
	}
	if model := strings.TrimSpace(upstreamModel); model != "" {
		raw, err := json.Marshal(model)
		if err != nil {
			return nil, err
		}
		doc["model"] = raw
	}
	if stream {
		doc["stream"] = json.RawMessage("true")
	} else {
		doc["stream"] = json.RawMessage("false")
	}
	return json.Marshal(doc)
}

// chatRequest builds the upstream OpenAI-compatible chat request. Client headers
// are not forwarded: they may carry the client's own Authorization.
func chatRequest(base, key, userAgent string, body []byte, stream bool) pluginapi.HTTPRequest {
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+key)
	headers.Set("Content-Type", "application/json")
	if strings.TrimSpace(userAgent) != "" {
		headers.Set("User-Agent", userAgent)
	}
	if stream {
		headers.Set("Accept", "text/event-stream")
	} else {
		headers.Set("Accept", "application/json")
	}
	return pluginapi.HTTPRequest{Method: http.MethodPost, URL: base + chatPath, Headers: headers, Body: body}
}

// execute answers executor.execute.
func execute(raw []byte) ([]byte, error) {
	return runExecutor(raw, false)
}

// executeStream answers executor.execute_stream.
func executeStream(raw []byte) ([]byte, error) {
	return runExecutor(raw, true)
}

func runExecutor(raw []byte, stream bool) ([]byte, error) {
	return runExecutorWithClient(raw, stream, nil)
}

// runExecutorWithClient runs one execution. The injected client is a test seam:
// dispatch always passes nil and the request carries no HTTPClient over the RPC
// envelope, so real calls use directClient.
func runExecutorWithClient(raw []byte, stream bool, client pluginapi.HostHTTPClient) ([]byte, error) {
	request, err := decodeExecutorRequest(raw)
	if err != nil {
		return nil, &pluginError{Code: pluginabi.ErrorCodeRequestScoped, Message: "invalid executor request: " + err.Error(), Status: http.StatusBadRequest}
	}
	if !acceptsChatFormat(request.Format) {
		return nil, &pluginError{
			Code:    pluginabi.ErrorCodeNotImplemented,
			Message: "unsupported format " + strconv.Quote(request.Format) + ": this executor serves chat-completions only",
			Status:  http.StatusBadRequest,
		}
	}
	payload := request.Payload
	if len(payload) == 0 {
		payload = request.OriginalRequest
	}
	if len(payload) == 0 {
		return nil, &pluginError{Code: pluginabi.ErrorCodeRequestScoped, Message: "empty request payload", Status: http.StatusBadRequest}
	}
	key := apiKeyForExecutor(request)
	if key == "" {
		return nil, &pluginError{
			Code:    "invalid_api_key",
			Message: "no Ollama Cloud API key available: add an ollama-cloud auth file or set plugins.configs." + pluginID + ".api_key",
			Status:  http.StatusUnauthorized,
		}
	}
	c := current()
	upstreamModel := resolveUpstreamModel(c, payloadModel(payload, request.Model))
	body, err := translateChatPayload(payload, upstreamModel, stream)
	if err != nil {
		return nil, &pluginError{Code: pluginabi.ErrorCodeRequestScoped, Message: err.Error(), Status: http.StatusBadRequest}
	}
	httpRequest := chatRequest(c.effectiveBaseURL(), key, c.UserAgent, body, stream)
	if client != nil {
		request.HTTPClient = client
	}
	upstream := executorClient(request.HTTPClient)
	if stream {
		return executeUpstreamStream(upstream, httpRequest)
	}
	return executeUpstream(upstream, httpRequest)
}

func executeUpstream(client pluginapi.HostHTTPClient, request pluginapi.HTTPRequest) ([]byte, error) {
	response, err := client.Do(context.Background(), request)
	if err != nil {
		return nil, &pluginError{
			Code:    pluginabi.ErrorCodeTransientTransport,
			Message: "Ollama Cloud request failed: " + err.Error(),
			Status:  http.StatusBadGateway,
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, upstreamError(response.StatusCode, response.Headers, response.Body)
	}
	headers := make(http.Header)
	headers.Set("Content-Type", firstNonEmpty(response.Headers.Get("Content-Type"), "application/json"))
	return envelope(pluginapi.ExecutorResponse{Payload: response.Body, Headers: headers}, nil)
}

func executeUpstreamStream(client pluginapi.HostHTTPClient, request pluginapi.HTTPRequest) ([]byte, error) {
	response, err := client.DoStream(context.Background(), request)
	if err != nil {
		return nil, &pluginError{
			Code:    pluginabi.ErrorCodeTransientTransport,
			Message: "Ollama Cloud stream request failed: " + err.Error(),
			Status:  http.StatusBadGateway,
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, upstreamError(response.StatusCode, response.Headers, drainChunks(response.Chunks, 8<<10))
	}
	chunks, err := relaySSE(response.Chunks)
	if err != nil {
		return nil, err
	}
	headers := make(http.Header)
	headers.Set("Content-Type", "text/event-stream")
	return envelope(executorStreamResult{Headers: headers, Chunks: chunks}, nil)
}

// relaySSE re-frames upstream bytes on SSE event boundaries. The host is
// tolerant of arbitrary chunk boundaries, but frame-aligned chunks survive both
// the deframing path (same-format streams) and the verbatim path (no translator
// installed) unchanged.
func relaySSE(chunks <-chan pluginapi.HTTPStreamChunk) ([]pluginapi.ExecutorStreamChunk, error) {
	framer := &sseFramer{}
	var out []pluginapi.ExecutorStreamChunk
	appendFrames := func(frames [][]byte) {
		for _, frame := range frames {
			out = append(out, pluginapi.ExecutorStreamChunk{Payload: frame})
		}
	}
	for chunk := range chunks {
		if len(chunk.Payload) > 0 {
			appendFrames(framer.push(chunk.Payload))
		}
		if chunk.Err != nil {
			return nil, &pluginError{
				Code:    pluginabi.ErrorCodeStreamTruncated,
				Message: "Ollama Cloud stream failed after " + strconv.Itoa(len(out)) + " chunks: " + chunk.Err.Error(),
				Status:  http.StatusBadGateway,
			}
		}
	}
	appendFrames(framer.flush())
	return out, nil
}

// sseFramer splits a byte stream into complete SSE events, keeping the blank
// line separator inside the frame so relayed bytes are identical to upstream.
type sseFramer struct {
	buffer []byte
}

func (f *sseFramer) push(chunk []byte) [][]byte {
	f.buffer = append(f.buffer, chunk...)
	var frames [][]byte
	for {
		index, separator := sseFrameEnd(f.buffer)
		if index < 0 {
			break
		}
		end := index + len(separator)
		frames = append(frames, append([]byte(nil), f.buffer[:end]...))
		f.buffer = append([]byte(nil), f.buffer[end:]...)
	}
	if len(f.buffer) >= maxSSEFrameBytes {
		frames = append(frames, append([]byte(nil), f.buffer...))
		f.buffer = nil
	}
	return frames
}

func (f *sseFramer) flush() [][]byte {
	if len(f.buffer) == 0 {
		return nil
	}
	frame := append([]byte(nil), f.buffer...)
	f.buffer = nil
	return [][]byte{frame}
}

// sseFrameEnd returns the index of the earliest frame separator in data and the
// separator itself, or -1 when no complete frame is buffered yet.
func sseFrameEnd(data []byte) (int, string) {
	indexLF := bytes.Index(data, []byte("\n\n"))
	indexCRLF := bytes.Index(data, []byte("\r\n\r\n"))
	switch {
	case indexLF < 0 && indexCRLF < 0:
		return -1, ""
	case indexCRLF >= 0 && (indexLF < 0 || indexCRLF < indexLF):
		return indexCRLF, "\r\n\r\n"
	default:
		return indexLF, "\n\n"
	}
}

// drainChunks collects a bounded prefix of a stream body so a non-2xx upstream
// response can be reported with its own message. It always reads until the
// channel closes: returning early would block the transport goroutine that is
// still writing to it.
func drainChunks(chunks <-chan pluginapi.HTTPStreamChunk, limit int) []byte {
	var body []byte
	for chunk := range chunks {
		if len(chunk.Payload) > 0 && len(body) < limit {
			body = append(body, chunk.Payload...)
		}
	}
	if len(body) > limit {
		body = body[:limit]
	}
	return body
}

// upstreamError maps an Ollama Cloud HTTP failure onto the host's error
// vocabulary so routing, cooldown and client status codes stay correct.
func upstreamError(status int, headers http.Header, body []byte) error {
	message := "Ollama Cloud returned HTTP " + strconv.Itoa(status)
	if snippet := bodySnippet(body); snippet != "" {
		message += ": " + snippet
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &pluginError{Code: "invalid_api_key", Message: message, Status: http.StatusUnauthorized}
	case status == http.StatusTooManyRequests:
		return &pluginError{
			Code:             pluginabi.ErrorCodeCredentialQuota,
			Message:          message,
			Status:           http.StatusTooManyRequests,
			RetryAfter:       retryAfterSeconds(headers),
			CredentialScoped: true,
		}
	case status == http.StatusNotFound:
		return &pluginError{Code: pluginabi.ErrorCodeModelNotFound, Message: message, Status: http.StatusNotFound}
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return &pluginError{Code: pluginabi.ErrorCodeRequestScoped, Message: message, Status: status}
	case status >= 500:
		return &pluginError{Code: "upstream_error", Message: message, Status: http.StatusBadGateway}
	default:
		return &pluginError{Code: "upstream_error", Message: message, Status: status}
	}
}

func retryAfterSeconds(headers http.Header) int {
	raw := strings.TrimSpace(headers.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 {
		return 0
	}
	return seconds
}

func bodySnippet(body []byte) string {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > errorBodySnippet {
		text = text[:errorBodySnippet] + "…"
	}
	return text
}

// executorClient returns the host transport when one was supplied and a direct
// client otherwise.
func executorClient(client pluginapi.HostHTTPClient) pluginapi.HostHTTPClient {
	if client != nil {
		return client
	}
	return directClient{}
}

var directHTTPClient = &http.Client{Timeout: executorTimeout}

// directClient talks to Ollama Cloud straight from the plugin. Out-of-process
// plugins never receive pluginapi.HostHTTPClient over the JSON envelope, so this
// is the path every real call takes; it also means upstream requests are not
// recorded by the host request log.
type directClient struct{}

func (directClient) Do(ctx context.Context, request pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	response, err := directDo(ctx, request)
	if err != nil {
		return pluginapi.HTTPResponse{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return pluginapi.HTTPResponse{}, err
	}
	return pluginapi.HTTPResponse{StatusCode: response.StatusCode, Headers: response.Header.Clone(), Body: body}, nil
}

func (directClient) DoStream(ctx context.Context, request pluginapi.HTTPRequest) (pluginapi.HTTPStreamResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	response, err := directDo(ctx, request)
	if err != nil {
		return pluginapi.HTTPStreamResponse{}, err
	}
	chunks := make(chan pluginapi.HTTPStreamChunk)
	go func() {
		defer close(chunks)
		defer response.Body.Close()
		buffer := make([]byte, streamReadBuffer)
		for {
			read, errRead := response.Body.Read(buffer)
			if read > 0 {
				payload := append([]byte(nil), buffer[:read]...)
				select {
				case <-ctx.Done():
					return
				case chunks <- pluginapi.HTTPStreamChunk{Payload: payload}:
				}
			}
			if errRead != nil {
				if !errors.Is(errRead, io.EOF) {
					select {
					case chunks <- pluginapi.HTTPStreamChunk{Err: errRead}:
					case <-ctx.Done():
					}
				}
				return
			}
		}
	}()
	return pluginapi.HTTPStreamResponse{StatusCode: response.StatusCode, Headers: response.Header.Clone(), Chunks: chunks}, nil
}

func directDo(ctx context.Context, request pluginapi.HTTPRequest) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	httpRequest, err := http.NewRequestWithContext(ctx, request.Method, request.URL, bytes.NewReader(request.Body))
	if err != nil {
		return nil, err
	}
	for name, values := range request.Headers {
		for _, value := range values {
			httpRequest.Header.Add(name, value)
		}
	}
	return directHTTPClient.Do(httpRequest)
}
