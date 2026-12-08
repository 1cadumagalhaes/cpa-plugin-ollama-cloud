# Ollama Cloud for CLIProxyAPI

A CLIProxyAPI v8 plugin for Ollama Cloud. It provides four capabilities from one `.so`:

| Capability | What it does |
|---|---|
| `quota` | Included rolling session/weekly remaining fractions, their reset times, and purchased balance, from `GET https://ollama.com/api/balance` and `GET https://ollama.com/api/usage?range=30d`. |
| `auth` | Provider `ollama-cloud`. Ollama publishes no OAuth for third parties, so "login" is: paste an API key, the plugin validates it against `GET https://ollama.com/api/me` and stores it as a first-class auth file. |
| `model` | Publishes the configured `models:` list as the plugin's static catalog. |
| `executor` | Proxies `executor.execute` / `executor.execute_stream` to `POST https://ollama.com/v1/chat/completions` (OpenAI-compatible), passing responses and SSE frames through. |

## Install

After publishing, install `ollama-cloud-quota` from the CLIProxyAPI plugin store, then enable plugins and configure it:

```yaml
plugins:
  enabled: true
  configs:
    ollama-cloud-quota:
      enabled: true
      api_key: "${OLLAMA_API_KEY}"   # fallback key for quota, auth and executor
      base_url: "https://ollama.com" # optional; default is https://ollama.com
      user_agent: "cpa-plugin-ollama-cloud/0.2.0"
      models:                          # static catalog; empty = publish nothing
        - gpt-oss:120b
        - id: ollama-qwen-coder       # host-facing id sent by clients
          name: qwen3-coder:480b      # Ollama Cloud model name sent upstream
          display_name: Qwen3 Coder 480B
```

Place the Ollama Cloud key in the `api_key` field of this plugin configuration. The plugin registers its own quota provider (`ollama-cloud`); CLIProxyAPI quota providers are selected by their supported provider keys, so this does not attach to generic `openai-compatibility` credentials. Protect the configuration file with the same access controls as other credentials.

### Login (API key, no OAuth)

```bash
# 1. start: the key travels in the query, never in the URL the user opens
curl -s -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" \
  'http://localhost:8317/v0/management/ollama-cloud-auth-url?api_key=YOUR_OLLAMA_KEY'
# -> {"status":"ok","url":"https://ollama.com/settings/keys","state":"ollama-cloud-..."}

# 2. poll: the plugin validates the key against POST /api/me and writes the auth file
curl -s -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" \
  'http://localhost:8317/v0/management/get-auth-status?state=ollama-cloud-...'
```

Without `?api_key=` the plugin falls back to the key in `configs.ollama-cloud-quota.api_key`. A rejected key answers with `status: error` and the upstream message; a valid one writes an auth file whose id is derived from the key (`ollama-cloud-<hash>`), so re-authenticating the same key updates one record instead of creating duplicates.

`auth.parse` is offline on purpose (it cannot call the network while the host loads auth files), and `auth.refresh` re-validates the key: a rejected key fails the refresh, a transient upstream failure leaves the credential untouched.

### Models and routing

The model catalog is exactly what `models:` contains. When the list is empty the plugin publishes an empty catalog and logs a warning — it never invents model names, so no Ollama Cloud model becomes routable until you list it. Model ids are matched case-insensitively; an id that is already an Ollama Cloud name passes through unchanged, so `models: [qwen3-coder:480b]` needs no `id`/`name` mapping.

Build locally with `make` (the arm64 target needs docker and a cross toolchain). The Linux shared objects are emitted to `dist/`.

## Medido end-to-end (CPA v8.1.18, arm64, container isolado)

Rodado contra o host real, com **zero** credenciais de modelo e nenhum bloco
`openai-compatibility` — só o plugin:

| Passo | Resultado |
|---|---|
| `GET /v1/models` | `["ollama/gpt-oss:120b","ollama/glm-5.4"]`, `owned_by: ollama-cloud` |
| login (`-auth-url` + `get-auth-status`) | responde `{"status":"ok"}`, cria `ollama-cloud-<hash>.json`, `provider=ollama-cloud`, label `Ollama Cloud` |
| `/v1/chat/completions` | 200 com resposta real do modelo |
| `/v1/chat/completions` com `stream:true` | 12 frames SSE reais |
| `GET /plugins/ollama-cloud-quota/quota?auth_index=<plugin>` | janelas de cota reais |

Duas armadilhas que só aparecem com o host no ar:

1. **`executor_model_scope` tem de ser `"static"`.** Com `"both"` (ou vazio) e um
   `AuthProvider` declarado, o host não registra o catálogo estático — `/v1/models`
   volta vazio e o roteamento responde `unknown provider for model`.
2. **Modelo estático sem credencial responde `auth_not_found`.** Publicar modelos
   não basta: o host exige uma credencial do provider `ollama-cloud`, ou seja, o
   login (ou o `api_key` no config, que gera a credencial) precisa acontecer antes
   de qualquer request.

O que continua **não verificado**: `auth.refresh` com `NextRefreshAfter` zero
(pode revalidar a cada ciclo em vez de esperar), interpretação das séries diárias
de `/api/usage`, e paridade de tool-calls — o relay é framing-agnóstico, mas nenhum
teste com `tools` foi rodado.

### v0.1.1 — credencial de api-key

O host só entrega o `HTTPClient` para providers que o plugin declara em
`QuotaDescribe.SupportedProviders`, e a credencial de `openai-compatibility: ollama-cloud`
aparece como `openai-compatible-ollama-cloud` — sem esse nome, o fetch falhava com
`host HTTP client is unavailable`. Agora os dois nomes são declarados e, quando o host
não fornece client (credencial api-key), o plugin usa um client próprio com timeout.

## Por que não tem login OAuth nem cota na tela

Medido contra CPA v8.1.18 e a API real, nesta ordem:

1. **Ollama não tem OAuth para terceiros.** `ollama.com/signin` redireciona para
   WorkOS (`client_id=client_01JX0QMHD43PFFCCNXH82A6K8B`,
   `redirect_uri=https://ollama.com/auth/callback`) — authorization-code do
   dashboard deles, não de clientes. `/.well-known/oauth-authorization-server`,
   `/.well-known/openid-configuration`, `/api/device` e `/api/token` não existem
   (404). O `ollama signin` local é par Ed25519 + challenge-response, que exigiria
   a chave privada na máquina do gateway.
2. **O host não expõe credencial api-key ao plugin.** `host.auth.list` devolveu
   5 credenciais — as 5 OAuth; a do bloco `openai-compatibility` não aparece.
   Logo o plugin não consegue descobrir `auth_index` nem ler a chave sozinho.
3. **`auth_index` é exigido pelo host antes do plugin.** `GET
   /plugins/ollama-cloud-quota/quota` sem `auth_index` responde 400 no host, então
   não há como o plugin resolver a credencial sozinho.
4. **A página Quota Management lista `/auth-files`.** Sem auth file, a Ollama não
   tem assento na tela.

Isso foi resolvido na v0.2.0 pelo plugin declarar **auth provider**
próprio (`auth.identifier`, `auth.login.start`, `auth.login.poll`, `auth.parse`),
como o `opencode-go-oauth` faz: o painel mostra um login, o "login" valida e grava
uma API key como credencial de primeira classe, e a cota passa a aparecer na tela
com `auth_index` próprio. É feature nova, não wiring.

> Implementado na v0.2.0: ver "Login (API key, no OAuth)" acima. O que acima é
> histórico permanece correto — a Ollama não tem OAuth de terceiros —, e por isso
> o login é colar uma API key em vez de um fluxo de navegador.
