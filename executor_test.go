package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const sseBody = "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\" there\"}}]}\n\ndata: [DONE]\n\n"

// executorPayload builds a stored executor request the way the host marshals it.
func executorPayload(t *testing.T, overrides map[string]any) []byte {
	t.Helper()
	base := map[string]any{
		"AuthID":       "ollama-cloud-abc",
		"AuthProvider": providerID,
		"Model":        "gpt-oss:120b",
		"Format":       "openai",
		"Stream":       false,
		"Payload":      []byte(`{"model":"gpt-oss:120b","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`),
		"StorageJSON":  []byte(`{"type":"ollama-cloud","api_key":"sk-stored"}`),
	}
	for key, value := range overrides {
		base[key] = value
	}
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal executor request: %v", err)
	}
	return raw
}

func TestTranslateChatPayload(t *testing.T) {
	const payload = `{"model":"oc-alias","stream":true,"messages":[{"role":"user","content":"hi"}],"temperature":0.7,"max_tokens":512,"nested":{"a":[1,2,3]}}`
	out, err := translateChatPayload([]byte(payload), "gpt-oss:120b", false)
	if err != nil {
		t.Fatalf("translateChatPayload: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	var model string
	if err := json.Unmarshal(decoded["model"], &model); err != nil {
		t.Fatalf("decode model: %v", err)
	}
	if model != "gpt-oss:120b" {
		t.Fatalf("model=%q, want the mapped Ollama name", model)
	}
	if string(decoded["stream"]) != "false" {
		t.Fatalf("stream=%s, want false for a non-streaming call", decoded["stream"])
	}
	const wantMessages = `[{"role":"user","content":"hi"}]`
	if string(decoded["messages"]) != wantMessages {
		t.Fatalf("messages=%s, want them preserved verbatim", decoded["messages"])
	}
	if string(decoded["temperature"]) != "0.7" {
		t.Fatalf("temperature=%s, want it preserved", decoded["temperature"])
	}
	if string(decoded["max_tokens"]) != "512" {
		t.Fatalf("max_tokens=%s, want the integer preserved without float rounding", decoded["max_tokens"])
	}
	if string(decoded["nested"]) != `{"a":[1,2,3]}` {
		t.Fatalf("nested=%s, want it preserved", decoded["nested"])
	}

	streamed, err := translateChatPayload([]byte(payload), "gpt-oss:120b", true)
	if err != nil {
		t.Fatalf("translateChatPayload(stream): %v", err)
	}
	if !bytes.Contains(streamed, []byte(`"stream":true`)) {
		t.Fatalf("streamed payload=%s, want stream true", streamed)
	}
}

func TestTranslateChatPayloadRejectsNonObjects(t *testing.T) {
	cases := map[string]string{
		"invalid json": `{"model":`,
		"null":         `null`,
		"array":        `[1,2]`,
		"scalar":       `"hello"`,
		"empty":        ``,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := translateChatPayload([]byte(payload), "m", false); err == nil {
				t.Fatalf("payload %q must be rejected", payload)
			}
		})
	}
}

func TestChatRequestShape(t *testing.T) {
	body := []byte(`{"model":"gpt-oss:120b","messages":[]}`)
	for _, stream := range []bool{false, true} {
		request := chatRequest("https://ollama.test", "sk-key", "ua/1", body, stream)
		if request.Method != http.MethodPost {
			t.Fatalf("method=%q, want POST", request.Method)
		}
		if request.URL != "https://ollama.test/v1/chat/completions" {
			t.Fatalf("url=%q", request.URL)
		}
		if got := request.Headers.Get("Authorization"); got != "Bearer sk-key" {
			t.Fatalf("Authorization=%q", got)
		}
		if got := request.Headers.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type=%q", got)
		}
		wantAccept := "application/json"
		if stream {
			wantAccept = "text/event-stream"
		}
		if got := request.Headers.Get("Accept"); got != wantAccept {
			t.Fatalf("Accept=%q, want %q", got, wantAccept)
		}
		if !bytes.Equal(request.Body, body) {
			t.Fatalf("body=%s, want it forwarded verbatim", request.Body)
		}
		if len(request.Headers) != 4 {
			t.Fatalf("headers=%v, want exactly Authorization, Content-Type, User-Agent and Accept", request.Headers)
		}
	}
	// Client headers must never be forwarded: they can carry the client's own key.
	request := chatRequest("https://ollama.test", "sk-key", "", body, false)
	if got := request.Headers.Get("X-Client"); got != "" {
		t.Fatalf("unexpected forwarded header %q", got)
	}
}

func TestExecutePassesUpstreamResponseThrough(t *testing.T) {
	setConfig(t, config{})
	const upstream = `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"message":{"content":"hello"}}]}`
	client := &fakeClient{responses: []pluginapi.HTTPResponse{{
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Type": []string{"application/json"}},
		Body:       []byte(upstream),
	}}}
	raw, err := runExecutorWithClient(executorPayload(t, nil), false, client)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	parsed := parseEnvelope(t, raw)
	if !parsed.OK {
		t.Fatalf("ok=false: %s", raw)
	}
	var response struct {
		Payload []byte      `json:"Payload"`
		Headers http.Header `json:"Headers"`
	}
	if err := json.Unmarshal(parsed.Result, &response); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if string(response.Payload) != upstream {
		t.Fatalf("payload=%s, want the upstream body verbatim", response.Payload)
	}
	if got := response.Headers.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type=%q", got)
	}

	if len(client.calls) != 1 {
		t.Fatalf("calls=%d, want 1", len(client.calls))
	}
	call := client.calls[0]
	if call.Method != http.MethodPost || call.URL != baseURL+chatPath {
		t.Fatalf("unexpected call: %s %s", call.Method, call.URL)
	}
	if got := call.Headers.Get("Authorization"); got != "Bearer sk-stored" {
		t.Fatalf("Authorization=%q, want the key from the auth record", got)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(call.Body, &sent); err != nil {
		t.Fatalf("decode sent body: %v", err)
	}
	var model string
	if err := json.Unmarshal(sent["model"], &model); err != nil {
		t.Fatalf("decode sent model: %v", err)
	}
	if model != "gpt-oss:120b" {
		t.Fatalf("model=%q", model)
	}
	if string(sent["stream"]) != "false" {
		t.Fatalf("stream=%s, want false", sent["stream"])
	}
}

func TestExecuteMapsAliasedModelName(t *testing.T) {
	setConfig(t, config{Models: []ModelEntry{{ID: "oc-alias", Name: "gpt-oss:120b"}}})
	client := &fakeClient{}
	payload := executorPayload(t, map[string]any{
		"Model":   "oc-alias",
		"Payload": []byte(`{"model":"oc-alias","messages":[]}`),
	})
	if _, err := runExecutorWithClient(payload, false, client); err != nil {
		t.Fatalf("execute: %v", err)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(client.calls[0].Body, &sent); err != nil {
		t.Fatalf("decode sent body: %v", err)
	}
	var model string
	if err := json.Unmarshal(sent["model"], &model); err != nil {
		t.Fatalf("decode sent model: %v", err)
	}
	if model != "gpt-oss:120b" {
		t.Fatalf("model=%q, want the mapped Ollama name", model)
	}
}

func TestExecuteFallsBackToOriginalRequestAndConfigKey(t *testing.T) {
	setConfig(t, config{APIKey: "sk-config"})
	client := &fakeClient{}
	payload := executorPayload(t, map[string]any{
		"Payload":         nil,
		"StorageJSON":     nil,
		"OriginalRequest": []byte(`{"model":"gpt-oss:120b","messages":[{"role":"user","content":"hi"}]}`),
	})
	if _, err := runExecutorWithClient(payload, false, client); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got := client.calls[0].Headers.Get("Authorization"); got != "Bearer sk-config" {
		t.Fatalf("Authorization=%q, want the configured key", got)
	}
}

func TestExecuteWithoutKeyFails(t *testing.T) {
	setConfig(t, config{APIKey: ""})
	payload := executorPayload(t, map[string]any{"StorageJSON": nil})
	_, err := runExecutorWithClient(payload, false, &fakeClient{})
	if err == nil {
		t.Fatal("a call without any key must fail")
	}
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) {
		t.Fatalf("err=%T, want *pluginError", err)
	}
	if pluginErr.Code != "invalid_api_key" || pluginErr.Status != http.StatusUnauthorized {
		t.Fatalf("unexpected error: %+v", pluginErr)
	}
}

func TestExecuteRejectsForeignFormat(t *testing.T) {
	setConfig(t, config{APIKey: "sk-config"})
	payload := executorPayload(t, map[string]any{"Format": "claude"})
	_, err := runExecutorWithClient(payload, false, &fakeClient{})
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) {
		t.Fatalf("err=%T, want *pluginError", err)
	}
	if pluginErr.Code != pluginabi.ErrorCodeNotImplemented {
		t.Fatalf("code=%q, want %q", pluginErr.Code, pluginabi.ErrorCodeNotImplemented)
	}
}

func TestExecuteRejectsEmptyPayload(t *testing.T) {
	setConfig(t, config{APIKey: "sk-config"})
	payload := executorPayload(t, map[string]any{"Payload": nil})
	_, err := runExecutorWithClient(payload, false, &fakeClient{})
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) || pluginErr.Code != pluginabi.ErrorCodeRequestScoped {
		t.Fatalf("err=%v, want a request_scoped error", err)
	}
}

func TestExecuteUpstreamErrorsMapToHostVocabulary(t *testing.T) {
	cases := []struct {
		name             string
		status           int
		headers          http.Header
		wantCode         string
		wantStatus       int
		wantScoped       bool
		wantRetryAfter   int
		wantBodyIncluded bool
	}{
		{name: "unauthorized", status: http.StatusUnauthorized, wantCode: "invalid_api_key", wantStatus: http.StatusUnauthorized},
		{name: "rate limited", status: http.StatusTooManyRequests, headers: http.Header{"Retry-After": []string{"30"}}, wantCode: pluginabi.ErrorCodeCredentialQuota, wantStatus: http.StatusTooManyRequests, wantScoped: true, wantRetryAfter: 30, wantBodyIncluded: true},
		{name: "model missing", status: http.StatusNotFound, wantCode: pluginabi.ErrorCodeModelNotFound, wantStatus: http.StatusNotFound},
		{name: "bad request", status: http.StatusBadRequest, wantCode: pluginabi.ErrorCodeRequestScoped, wantStatus: http.StatusBadRequest, wantBodyIncluded: true},
		{name: "server error", status: http.StatusInternalServerError, wantCode: "upstream_error", wantStatus: http.StatusBadGateway, wantBodyIncluded: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setConfig(t, config{APIKey: "sk-config"})
			body := []byte(`{"error":"boom: it broke"}`)
			client := &fakeClient{responses: []pluginapi.HTTPResponse{{
				StatusCode: tc.status,
				Headers:    tc.headers,
				Body:       body,
			}}}
			payload := executorPayload(t, map[string]any{"StorageJSON": nil})
			env, err := executeUpstreamErrorForTest(t, payload, client)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			if env.Error == nil {
				t.Fatalf("ok envelope, want an error: %s", env.Result)
			}
			if env.Error.Code != tc.wantCode {
				t.Fatalf("code=%q, want %q", env.Error.Code, tc.wantCode)
			}
			if env.Error.HTTPStatus != tc.wantStatus {
				t.Fatalf("http_status=%d, want %d", env.Error.HTTPStatus, tc.wantStatus)
			}
			if env.Error.CredentialScoped != tc.wantScoped {
				t.Fatalf("credential_scoped=%v, want %v", env.Error.CredentialScoped, tc.wantScoped)
			}
			if env.Error.RetryAfterSeconds != tc.wantRetryAfter {
				t.Fatalf("retry_after_seconds=%d, want %d", env.Error.RetryAfterSeconds, tc.wantRetryAfter)
			}
			if tc.wantBodyIncluded && !strings.Contains(env.Error.Message, "it broke") {
				t.Fatalf("message=%q, want the upstream body snippet", env.Error.Message)
			}
		})
	}
}

// executeUpstreamErrorForTest runs one execution and returns the rendered error
// envelope, which is what the C ABI hands back to the host.
func executeUpstreamErrorForTest(t *testing.T, payload []byte, client pluginapi.HostHTTPClient) (testEnvelope, error) {
	t.Helper()
	_, err := runExecutorWithClient(payload, false, client)
	if err == nil {
		return testEnvelope{}, nil
	}
	return parseEnvelope(t, errorEnvelope(err)), nil
}

func TestExecuteTransportFailureIsTransient(t *testing.T) {
	setConfig(t, config{APIKey: "sk-config"})
	client := &fakeClient{err: errors.New("dial tcp 1.2.3.4:443: connect: connection refused")}
	_, err := runExecutorWithClient(executorPayload(t, nil), false, client)
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) {
		t.Fatalf("err=%T, want *pluginError", err)
	}
	if pluginErr.Code != pluginabi.ErrorCodeTransientTransport || pluginErr.Status != http.StatusBadGateway {
		t.Fatalf("unexpected error: %+v", pluginErr)
	}
}

func TestExecuteStreamRelaysFrames(t *testing.T) {
	setConfig(t, config{})
	// Split the upstream body at arbitrary byte boundaries, as a real socket does.
	var frames [][]byte
	previous := 0
	for _, cut := range []int{len(sseBody) / 5, len(sseBody) / 2, (3 * len(sseBody)) / 4} {
		frames = append(frames, []byte(sseBody[previous:cut]))
		previous = cut
	}
	frames = append(frames, []byte(sseBody[previous:]))
	client := &fakeClient{frames: frames}
	raw, err := runExecutorWithClient(executorPayload(t, nil), true, client)
	if err != nil {
		t.Fatalf("execute_stream: %v", err)
	}
	parsed := parseEnvelope(t, raw)
	if !parsed.OK {
		t.Fatalf("ok=false: %s", raw)
	}
	var result struct {
		Headers http.Header `json:"headers"`
		Chunks  []struct {
			Payload []byte `json:"Payload"`
		} `json:"chunks"`
	}
	if err := json.Unmarshal(parsed.Result, &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if got := result.Headers.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type=%q", got)
	}
	if len(result.Chunks) != 3 {
		t.Fatalf("chunks=%d, want one per SSE event", len(result.Chunks))
	}
	var relayed []byte
	for index, chunk := range result.Chunks {
		relayed = append(relayed, chunk.Payload...)
		if !strings.HasSuffix(string(chunk.Payload), "\n\n") {
			t.Fatalf("chunk %d is not frame aligned: %q", index, chunk.Payload)
		}
	}
	if string(relayed) != sseBody {
		t.Fatalf("relayed bytes differ from upstream:\n got %q\nwant %q", relayed, sseBody)
	}
	if lines := strings.Count(string(relayed), "data: "); lines != 3 {
		t.Fatalf("data frames=%d, want 3", lines)
	}

	// The upstream call must have requested a stream.
	if len(client.calls) != 1 {
		t.Fatalf("calls=%d, want 1", len(client.calls))
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(client.calls[0].Body, &sent); err != nil {
		t.Fatalf("decode sent body: %v", err)
	}
	if string(sent["stream"]) != "true" {
		t.Fatalf("stream=%s, want true", sent["stream"])
	}
	if got := client.calls[0].Headers.Get("Accept"); got != "text/event-stream" {
		t.Fatalf("Accept=%q", got)
	}
}

func TestSSEFramerHandlesCRLFAndRemainder(t *testing.T) {
	framer := &sseFramer{}
	if frames := framer.push([]byte("data: a\r\n\r\ndata: b")); len(frames) != 1 || string(frames[0]) != "data: a\r\n\r\n" {
		t.Fatalf("frames=%q, want the CRLF frame only", frames)
	}
	frames := framer.flush()
	if len(frames) != 1 || string(frames[0]) != "data: b" {
		t.Fatalf("flush frames=%q, want the trailing partial frame", frames)
	}
	if leftover := framer.flush(); len(leftover) != 0 {
		t.Fatalf("second flush=%q, want nothing", leftover)
	}
}

func TestExecuteStreamBoundedWhenNoFramesArrive(t *testing.T) {
	framer := &sseFramer{}
	// One oversized push must not be buffered indefinitely.
	oversized := bytes.Repeat([]byte("x"), maxSSEFrameBytes+1)
	frames := framer.push(oversized)
	if len(frames) != 1 || len(frames[0]) != len(oversized) {
		t.Fatalf("frames=%d len=%d, want the buffer flushed in one piece", len(frames), len(frames[0]))
	}
	if remaining := framer.flush(); len(remaining) != 0 {
		t.Fatalf("flush=%q, want an empty buffer", remaining)
	}
}

func TestExecuteStreamUpstreamErrorUsesStreamStatus(t *testing.T) {
	setConfig(t, config{APIKey: "sk-config"})
	chunks := make(chan pluginapi.HTTPStreamChunk, 1)
	chunks <- pluginapi.HTTPStreamChunk{Payload: []byte(`{"error":"quota exhausted"}`)}
	close(chunks)
	client := &fakeClient{streams: []pluginapi.HTTPStreamResponse{{
		StatusCode: http.StatusTooManyRequests,
		Headers:    http.Header{"Retry-After": []string{"60"}},
		Chunks:     chunks,
	}}}
	_, err := runExecutorWithClient(executorPayload(t, nil), true, client)
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) {
		t.Fatalf("err=%T, want *pluginError", err)
	}
	if pluginErr.Code != pluginabi.ErrorCodeCredentialQuota || pluginErr.Status != http.StatusTooManyRequests {
		t.Fatalf("unexpected error: %+v", pluginErr)
	}
	if pluginErr.RetryAfter != 60 || !pluginErr.CredentialScoped {
		t.Fatalf("unexpected cooldown hints: %+v", pluginErr)
	}
	if !strings.Contains(pluginErr.Message, "quota exhausted") {
		t.Fatalf("message=%q, want the upstream body", pluginErr.Message)
	}
}

func TestExecuteStreamReadErrorIsTruncation(t *testing.T) {
	setConfig(t, config{})
	client := &fakeClient{frames: [][]byte{[]byte("data: a\n\n")}, streamErr: errors.New("unexpected EOF")}
	_, err := runExecutorWithClient(executorPayload(t, nil), true, client)
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) {
		t.Fatalf("err=%T, want *pluginError", err)
	}
	if pluginErr.Code != pluginabi.ErrorCodeStreamTruncated {
		t.Fatalf("code=%q, want %q", pluginErr.Code, pluginabi.ErrorCodeStreamTruncated)
	}
}

func TestErrorEnvelopeShape(t *testing.T) {
	env := parseEnvelope(t, errorEnvelope(&pluginError{Code: "invalid_api_key", Message: "nope", Status: http.StatusUnauthorized}))
	if env.OK || env.Error == nil {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	if env.Error.Code != "invalid_api_key" || env.Error.HTTPStatus != http.StatusUnauthorized || env.Error.Message != "nope" {
		t.Fatalf("unexpected error: %+v", env.Error)
	}
	// Errors from the untouched quota paths keep the legacy plugin_error code.
	legacy := parseEnvelope(t, errorEnvelope(errors.New("plugin config api_key is required")))
	if legacy.OK || legacy.Error == nil || legacy.Error.Code != "plugin_error" {
		t.Fatalf("unexpected legacy envelope: %+v", legacy)
	}
	if legacy.Error.HTTPStatus != 0 {
		t.Fatalf("http_status=%d, want 0 so the host applies its own default", legacy.Error.HTTPStatus)
	}
}

func TestExecutorIdentifier(t *testing.T) {
	raw, err := dispatch(pluginabi.MethodExecutorIdentifier, nil)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	var result struct {
		Identifier string `json:"identifier"`
	}
	if err := json.Unmarshal(parseEnvelope(t, raw).Result, &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Identifier != providerID {
		t.Fatalf("identifier=%q, want %q (the model registration provider)", result.Identifier, providerID)
	}
}

func TestCountTokensIsNotImplemented(t *testing.T) {
	_, err := dispatch(pluginabi.MethodExecutorCountTokens, executorPayload(t, nil))
	var pluginErr *pluginError
	if !errors.As(err, &pluginErr) {
		t.Fatalf("err=%T, want *pluginError", err)
	}
	if pluginErr.Code != pluginabi.ErrorCodeNotImplemented {
		t.Fatalf("code=%q, want %q", pluginErr.Code, pluginabi.ErrorCodeNotImplemented)
	}
}

func TestDrainChunksBoundedAndFullyDrained(t *testing.T) {
	const limit = 64
	chunks := make(chan pluginapi.HTTPStreamChunk)
	senderDone := make(chan struct{})
	go func() {
		defer close(senderDone)
		defer close(chunks)
		for index := 0; index < 40; index++ {
			chunks <- pluginapi.HTTPStreamChunk{Payload: bytes.Repeat([]byte("e"), 16)}
		}
	}()
	body := drainChunks(chunks, limit)
	if len(body) != limit {
		t.Fatalf("body=%d bytes, want it capped at %d", len(body), limit)
	}
	select {
	case <-senderDone:
	case <-time.After(2 * time.Second):
		t.Fatal("drainChunks returned before the sender finished: the transport goroutine would leak")
	}
}
