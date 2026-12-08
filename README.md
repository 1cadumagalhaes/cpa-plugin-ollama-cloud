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

O caminho para as duas coisas ao mesmo tempo é o plugin declarar **auth provider**
próprio (`auth.identifier`, `auth.login.start`, `auth.login.poll`, `auth.parse`),
como o `opencode-go-oauth` faz: o painel mostra um login, o "login" valida e grava
uma API key como credencial de primeira classe, e a cota passa a aparecer na tela
com `auth_index` próprio. É feature nova, não wiring.
