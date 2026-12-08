package main

import (
	"encoding/json"
	"errors"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// pluginError carries a structured plugin failure across the RPC envelope, so
// the host can map it to an HTTP status and to credential/model cooldown
// behaviour (see pluginabi.Error).
type pluginError struct {
	Code             string
	Message          string
	Status           int
	RetryAfter       int
	CredentialScoped bool
}

func (e *pluginError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *pluginError) abiError() *pluginabi.Error {
	return &pluginabi.Error{
		Code:              e.Code,
		Message:           e.Message,
		HTTPStatus:        e.Status,
		RetryAfterSeconds: e.RetryAfter,
		CredentialScoped:  e.CredentialScoped,
	}
}

// errorEnvelope renders a dispatch error as the host's pluginabi.Envelope. A
// *pluginError keeps its code, HTTP status and cooldown hints; anything else
// falls back to the generic plugin_error code, which is what every handler in
// this plugin returned before v0.2.0.
func errorEnvelope(err error) []byte {
	var pErr *pluginError
	if errors.As(err, &pErr) && pErr != nil {
		raw, errMarshal := json.Marshal(pluginabi.Envelope{OK: false, Error: pErr.abiError()})
		if errMarshal == nil {
			return raw
		}
	}
	raw, _ := json.Marshal(pluginabi.Envelope{OK: false, Error: pluginabi.NewError("plugin_error", err.Error())})
	return raw
}
