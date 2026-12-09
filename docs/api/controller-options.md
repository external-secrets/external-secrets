---
hide:
  - toc
---

# Controller Options

The external-secrets binary includes three components: `core controller`, `certcontroller` and `webhook`.

## Core Controller Flags

The core controller is invoked without a subcommand and can be configured with the following flags:

| Name                                          | Type     | Default | Description                                                                                                                                                        |
|-----------------------------------------------|----------|---------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `--client-burst`                              | int      | 100     | Maximum Burst allowed to be passed to rest.Client                                                                                                                  |
| `--client-qps`                                | float32  | 50      | QPS configuration to be passed to rest.Client                                                                                                                      |
| `--concurrent`                                | int      | 1       | The number of concurrent reconciles.                                                                                                                               |
| `--controller-class`                          | string   | default | The controller is instantiated with a specific controller name and filters ES based on this property                                                               |
| `--enable-cluster-external-secret-reconciler` | boolean  | true    | Enables the cluster external secret reconciler.                                                                                                                    |
| `--enable-cluster-store-reconciler`           | boolean  | true    | Enables the cluster store 
reconciler.                                                                                        
| `--enable-secret-store-reconciler`            | boolean  | true    | Enables the secret store reconciler                                      |
| `--enable-push-secret-reconciler`             | boolean  | true    | Enables the push secret reconciler.                                                                                                                                |
| `--enable-cluster-push-secret-reconciler`     | boolean  | true    | Enables the cluster push secret reconciler.                                                                                                                        |
| `--enable-secrets-caching`                    | boolean  | false   | Enable secrets caching for ALL secrets in the cluster (WARNING: can increase memory usage).                                                                        |
| `--enable-configmaps-caching`                 | boolean  | false   | Enable configmaps caching for ALL configmaps in the cluster (WARNING: can increase memory usage).                                                                  |
| `--enable-managed-secrets-caching`            | boolean  | true    | Enable secrets caching for secrets managed by an ExternalSecret.                                                                                                   |
| `--enable-flood-gate`                         | boolean  | true    | Enable flood gate. External secret will be reconciled only if the ClusterStore or Store have an healthy or unknown state.                                          |
| `--enable-extended-metric-labels`             | boolean  | true    | Enable recommended kubernetes annotations as labels in metrics.                                                                                                    |
| `--enable-leader-election`                    | boolean  | false   | Enable leader election for controller manager. Enabling this will ensure there is only one active controller manager.                                              |
| `--enable-vault-token-cache`                   | boolean  | false   | Enable Vault token cache. External secrets will reuse the Vault token without creating a new one on each request.                                                |
| `--vault-token-cache-size`                     | int      | 0       | Maximum size of Vault token cache. Only used if --enable-vault-token-cache is set.                                                                                |
| `--enable-dvls-client-cache`                  | boolean  | false   | Enable DVLS client cache. Stores that share a server and application credentials reuse one DVLS session instead of logging in on each reconciliation. |
| `--dvls-client-cache-size`                    | int      | 1024    | Maximum size of the DVLS client cache. Only used if --enable-dvls-client-cache is set.                                                                            |
| `--experimental-enable-aws-session-cache`     | boolean  | false   | DEPRECATED: this flag is no longer used and will be removed since aws sdk v2 has its own session cache.                                                            |
| `--help`                                      |          |         | help for external-secrets                                                                                                                                          |
| `--loglevel`                                  | string   | info    | loglevel to use, one of: debug, info, warn, error, dpanic, panic, fatal                                                                                            |
| `--zap-time-encoding`                         | string   | epoch   | time encoding to use, one of: epoch, millis, nano, iso8601, rfc3339, rfc3339nano                                                                                   |
| `--live-addr`                                 | string   | :8082   | The address the live endpoint binds to                                                                                                                             |
| `--metrics-addr`                              | string   | :8080   | The address the metric endpoint binds to.                                                                                                                          |
| `--namespace`                                 | string   | -       | watch external secrets scoped in the provided namespace only. ClusterSecretStore can be used but only work if it doesn't reference resources from other namespaces |
| `--store-requeue-interval`                    | duration | 5m0s    | Default Time duration between reconciling (Cluster)SecretStores                                                                                                    |
| `--enable-http2`                              | boolean  | false   | If set, HTTP/2 will be enabled for the metrics server                                                                                                              |

### Debug-level logging

Setting `--loglevel=debug` (Helm: `log.level: debug`) enables additional log lines that are suppressed at the default `info` level. These include:

- **Secret deletion** -- logged when the controller deletes a managed Secret because the provider returned no data and `DeletionPolicy=Delete` is set. Fields: `secret`, `namespace`, `reason`.
- **Managed secret cleanup** -- logged when a managed Secret is deleted because its owning ExternalSecret was deleted. Fields: `secret`, `namespace`, `reason`.
- **Orphaned secret cleanup** -- logged when an orphaned Secret is deleted. Fields: `secret`, `namespace`.
- **Secret data key diff** -- logged after every update where data keys actually changed (keys added, updated, removed, or emptied). Only key names are logged, never their values. Fields: `secret`, `namespace`, `added`, `updated`, `removed`, `emptied`.
- **ExternalSecret template render** -- logs `template render started` and `template render finished` for Secret and generic targets, with the ExternalSecret namespace/name but no template or secret values. An unmatched start in the previous pod's logs can help locate a render interrupted by an OOM kill, but logs may not flush before the process dies and multiple renders can run concurrently.

These messages can be used to build alerting rules on destructive operations. The diff computation is skipped entirely when debug logging is not enabled, so there is no performance impact at the default log level.

## Cert Controller Flags

| Name                       | Type     | Default                  | Descripton                                                                                                            |
|----------------------------|----------|--------------------------|-----------------------------------------------------------------------------------------------------------------------|
| `--crd-requeue-interval`   | duration | 5m0s                     | Time duration between reconciling CRDs for new certs                                                                  |
| `--enable-leader-election` | boolean  | false                    | Enable leader election for controller manager. Enabling this will ensure there is only one active controller manager. |
| `--healthz-addr`           | string   | :8081                    | The address the health endpoint binds to.                                                                             |
| `--help`                   |          |                          | help for certcontroller                                                                                               |
| `--loglevel`               | string   | info                     | loglevel to use, one of: debug, info, warn, error, dpanic, panic, fatal                                               |
| `--zap-time-encoding`      | string   | epoch                    | time encoding to use, one of: epoch, millis, nano, iso8601, rfc3339, rfc3339nano                                      |
| `--metrics-addr`           | string   | :8080                    | The address the metric endpoint binds to.                                                                             |
| `--secret-name`            | string   | external-secrets-webhook | Secret to store certs for webhook                                                                                     |
| `--secret-namespace`       | string   | default                  | namespace of the secret to store certs                                                                                |
| `--service-name`           | string   | external-secrets-webhook | Webhook service name                                                                                                  |
| `--service-namespace`      | string   | default                  | Webhook service namespace                                                                                             |
| `--enable-http2`           | boolean  | false                    | If set, HTTP/2 will be enabled for the metrics server                                                                 |

## Serving TLS Policy

The controller, certcontroller, and webhook use the same TLS settings. The webhook always serves TLS; metrics TLS settings apply only when `--metrics-secure=true`. These settings do not affect outbound provider connections.

- Unset TLS flags leave Go's defaults unchanged, including its current minimum of TLS 1.2 and automatic cipher-suite and key-exchange selection. Prefer these defaults unless you need a specific security profile.
- `--tls-min-version` accepts only `1.2` or `1.3`. **Breaking change:** TLS 1.0 and 1.1 are rejected. Remove those overrides to use Go defaults, or set `1.2` or `1.3` explicitly.
- `--tls-ciphers` accepts only suites returned by [`tls.CipherSuites()`](https://pkg.go.dev/crypto/tls#CipherSuites), excluding suites Go marks insecure. It configures TLS 1.2 only; Go selects TLS 1.3 suites automatically.
- With `--enable-http2=true`, a custom TLS 1.2 cipher list must include `TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256` or `TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256`. Otherwise startup fails. Use Go's default cipher list or set `--tls-min-version=1.3` to avoid this requirement.
- `--tls-curve-preferences` accepts Go curve names (such as `X25519` and `CurveP256`), legacy P-curve aliases, or decimal IDs supported by the compiled Go toolchain. Blank entries are ignored. Go chooses the preference order.

The Helm values `tls.*` apply globally; `webhook.tls.*` and `certController.tls.*` provide component overrides. No separate legacy TLS compatibility mode is provided.

## Webhook Flags

| Name                   | Type     | Default                               | Description                                                                                                                                                                                                                                                                                                                                                                                                              |
|------------------------|----------|---------------------------------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `--cert-dir`           | string   | /tmp/k8s-webhook-server/serving-certs | path to check for certs                                                                                                                                                                                                                                                                                                                                                                                                  |
| `--check-interval`     | duration | 5m0s                                  | certificate check interval                                                                                                                                                                                                                                                                                                                                                                                               |
| `--dns-name`           | string   | localhost                             | DNS name to validate certificates with                                                                                                                                                                                                                                                                                                                                                                                   |
| `--healthz-addr`       | string   | :8081                                 | The address the health endpoint binds to.                                                                                                                                                                                                                                                                                                                                                                                |
| `--help`               |          |                                       | help for webhook                                                                                                                                                                                                                                                                                                                                                                                                         |
| `--loglevel`           | string   | info                                  | loglevel to use, one of: debug, info, warn, error, dpanic, panic, fatal                                                                                                                                                                                                                                                                                                                                                  |
| `--zap-time-encoding`  | string   | epoch                                 | time encoding to use, one of: epoch, millis, nano, iso8601, rfc3339, rfc3339nano                                                                                                                                                                                                                                                                                                                                         |
| `--lookahead-interval` | duration | 2160h0m0s (90d)                       | certificate check interval                                                                                                                                                                                                                                                                                                                                                                                               |
| `--metrics-addr`       | string   | :8080                                 | The address the metric endpoint binds to.                                                                                                                                                                                                                                                                                                                                                                                |
| `--port`               | number   | 10250                                 | Port number that the webhook server will serve.                                                                                                                                                                                                                                                                                                                                                                          |
| `--tls-ciphers`        | string   |                                       | comma separated list of tls ciphers allowed. This does not apply to TLS 1.3 as the ciphers are selected automatically. The order of this list does not give preference to the ciphers, the ordering is done automatically. Insecure suites are rejected. Available suites: https://pkg.go.dev/crypto/tls#CipherSuites. E.g. 'TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256' |
| `--tls-min-version`    | string   | Go default                            | minimum version of TLS supported (`1.2` or `1.3`).                                                                                                                                                                                                                                                                                                                                                                                        |
| `--enable-http2`       | boolean  | false                                 | If set, HTTP/2 will be enabled for the metrics and webhook servers                                                                                                                                                                                                                                                                                                                                                       |
