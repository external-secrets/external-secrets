### Custom WLIF endpoints and TLS

Public and private API environments can require different endpoints and TLS settings.
Use the following optional environment variables on the ESO controller, for example through
the Helm chart's `extraEnv`. Choose values appropriate for your environment.

| Variable | Purpose |
| --- | --- |
| `YANDEX_TOKEN_EXCHANGE_ENDPOINT` | Full HTTPS URL, including the path, for exchanging a Kubernetes JWT for an IAM token |
| `YANDEX_TOKEN_EXCHANGE_SERVER_NAME` | TLS server name for token exchange when the endpoint hostname differs from the name on its certificate |
| `YANDEX_WLIF_API_ENDPOINT` | Trusted gRPC endpoint discovery address in `host:port` format |
| `YANDEX_WLIF_API_CA_FILE` | Path to a PEM CA bundle mounted in the controller for gRPC discovery and data requests |

These settings apply to all WLIF Stores handled by the controller. A WLIF Store can omit
`apiEndpoint`, or set it to exactly the controller's trusted discovery address.

`YANDEX_WLIF_API_CA_FILE` configures gRPC trust only. The controller must also trust the
HTTPS token exchange endpoint's certificate chain. A WLIF Store does not support `caProvider`;
configure its gRPC CA bundle on the controller.
