package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// recordedCall is one HTTP request the fake client observed.
type recordedCall struct {
	Method  string
	URL     string
	Headers http.Header
	Body    []byte
}

// fakeClient is a pluginapi.HostHTTPClient that records requests and replays
// canned responses. The host never hands a client to an out-of-process plugin,
// so this stands in for the network.
type fakeClient struct {
	responses []pluginapi.HTTPResponse
	streams   []pluginapi.HTTPStreamResponse
	frames    [][]byte
	streamErr error
	err       error
	calls     []recordedCall
}

func (f *fakeClient) record(request pluginapi.HTTPRequest) {
	f.calls = append(f.calls, recordedCall{
		Method:  request.Method,
		URL:     request.URL,
		Headers: request.Headers.Clone(),
		Body:    append([]byte(nil), request.Body...),
	})
}

func (f *fakeClient) Do(_ context.Context, request pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	f.record(request)
	if f.err != nil {
		return pluginapi.HTTPResponse{}, f.err
	}
	if len(f.responses) == 0 {
		return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: []byte(`{"ok":true}`)}, nil
	}
	response := f.responses[0]
	f.responses = f.responses[1:]
	return response, nil
}

func (f *fakeClient) DoStream(_ context.Context, request pluginapi.HTTPRequest) (pluginapi.HTTPStreamResponse, error) {
	f.record(request)
	if f.err != nil {
		return pluginapi.HTTPStreamResponse{}, f.err
	}
	if len(f.streams) > 0 {
		response := f.streams[0]
		f.streams = f.streams[1:]
		if response.Chunks != nil {
			return response, nil
		}
	}
	chunks := make(chan pluginapi.HTTPStreamChunk, len(f.frames)+1)
	for _, frame := range f.frames {
		chunks <- pluginapi.HTTPStreamChunk{Payload: frame}
	}
	if f.streamErr != nil {
		chunks <- pluginapi.HTTPStreamChunk{Err: f.streamErr}
	}
	close(chunks)
	return pluginapi.HTTPStreamResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": []string{"text/event-stream"}}, Chunks: chunks}, nil
}

// setConfig installs a plugin config for the duration of one test.
func setConfig(t *testing.T, c config) {
	t.Helper()
	previous := current()
	active.Store(c)
	t.Cleanup(func() { active.Store(previous) })
}

// testEnvelope mirrors pluginabi.Envelope so tests can assert ok/result/error.
type testEnvelope struct {
	OK     bool             `json:"ok"`
	Result json.RawMessage  `json:"result"`
	Error  *pluginabi.Error `json:"error"`
}

func parseEnvelope(t *testing.T, raw []byte) testEnvelope {
	t.Helper()
	var parsed testEnvelope
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("decode envelope: %v (raw=%s)", err, raw)
	}
	return parsed
}
