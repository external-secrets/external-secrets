### Custom WLIF endpoints and TLS

Public and private API environments can require different endpoints and TLS settings.
Configure gRPC endpoint discovery with the provider's `apiEndpoint` field and its trusted
CA certificates with `caProvider.certSecretRef`, as with other authentication methods.

The following optional environment variables configure HTTPS token exchange for all WLIF
Stores handled by the ESO controller. Set them through the Helm chart's `extraEnv`,
using values appropriate for your environment.

| Variable | Purpose |
| --- | --- |
| `YANDEX_TOKEN_EXCHANGE_ENDPOINT` | Full HTTPS URL, including the path, for exchanging a Kubernetes JWT for an IAM token |
| `YANDEX_TOKEN_EXCHANGE_SERVER_NAME` | TLS server name for token exchange when the endpoint hostname differs from the name on its certificate |

`caProvider` configures gRPC trust only. The controller must also trust the HTTPS token
exchange endpoint's certificate chain.
