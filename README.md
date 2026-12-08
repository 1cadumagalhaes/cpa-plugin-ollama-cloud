# Ollama Cloud Quota for CLIProxyAPI

A CLIProxyAPI v8 quota plugin for Ollama Cloud. It shows the included rolling session and weekly remaining fractions, their reset times, and purchased balance. It calls `GET https://ollama.com/api/balance` and `GET https://ollama.com/api/usage?range=30d` with a bearer API key and explicit User-Agent.

## Install

After publishing, install `ollama-cloud-quota` from the CLIProxyAPI plugin store, then enable plugins and configure the API key:

```yaml
plugins:
  enabled: true
  configs:
    ollama-cloud-quota:
      enabled: true
      api_key: "${OLLAMA_API_KEY}"
      user_agent: "cpa-plugin-ollama-cloud/0.1.0"
```

Place the Ollama Cloud key in the `api_key` field of this plugin configuration. The plugin registers its own quota provider (`ollama-cloud`); CLIProxyAPI quota providers are selected by their supported provider keys, so this does not attach to generic `openai-compatibility` credentials. Protect the configuration file with the same access controls as other credentials.

Build locally with `make`. The Linux shared objects are emitted to `dist/`.

## Not verified

- The Ollama quota endpoints and response shapes were supplied as measured facts for this build; the live API was not called here.
- No end-to-end load against a running CLIProxyAPI management panel was performed.
- Ollama's usage series has no documented schema in the supplied response description; this plugin validates its envelope and exposes its range metadata alongside quota lines, but does not interpret per-day usage totals.
- API key configuration UI behavior and environment substitution depend on the host deployment and have not been verified.

### v0.1.1 — credencial de api-key

O host só entrega o `HTTPClient` para providers que o plugin declara em
`QuotaDescribe.SupportedProviders`, e a credencial de `openai-compatibility: ollama-cloud`
aparece como `openai-compatible-ollama-cloud` — sem esse nome, o fetch falhava com
`host HTTP client is unavailable`. Agora os dois nomes são declarados e, quando o host
não fornece client (credencial api-key), o plugin usa um client próprio com timeout.
