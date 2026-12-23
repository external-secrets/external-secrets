The Webhook generator is very similar to SecretStore generator, and provides a way to use external systems to generate sensitive information.

## HTTP Response Limit

Successful response bodies are limited to 10 MiB. A larger response fails generation with
an error instead of being loaded into controller memory. Configure the limit in bytes with
the controller's `--webhook-provider-max-response-size` flag. Helm installations can pass
the flag through `extraArgs.webhook-provider-max-response-size`.

## Output Keys and Values

Webhook calls are expected to produce valid JSON objects. All keys within that JSON object will be exported as keys to the kubernetes Secret.

## Service Account Tokens

{% raw %}
Service account token fetching is disabled by default. Start the controller with `--unsafe-allow-webhook-service-account-token-fetching` to enable it for Webhook generators and webhook SecretStores. Helm installations can set `extraArgs.unsafe-allow-webhook-service-account-token-fetching` to `true`. With this option, anyone that can create a Webhook can call external APIs using `external-secrets.io/type: webhook` labeled service accounts in that namespace.

Set `serviceAccountRef` to request a short-lived Kubernetes service account token. The token is available to URL, header, and body templates as `{{ .serviceAccount.token }}`.
The referenced ServiceAccount must have the label `external-secrets.io/type: webhook`.

```yaml
apiVersion: generators.external-secrets.io/v1alpha1
kind: Webhook
metadata:
  name: oidc-token-exchange
spec:
  serviceAccountRef:
    name: workload
    audiences:
      - api.example.com
  method: POST
  url: https://api.example.com/token
  headers:
    Content-Type: application/json
  body: |
    {"oidcToken":"{{ .serviceAccount.token }}"}
  result:
    jsonPath: "$.credentials"
```

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: workload
  labels:
    external-secrets.io/type: webhook
```

{% endraw %}

The controller needs `create` permission for `serviceaccounts/token`. The Helm chart grants this permission when `rbac.serviceAccountTokenCreate` is enabled.

Generators are namespace-scoped. Omit `serviceAccountRef.namespace`, or set it to the namespace of the `ExternalSecret` or `PushSecret` that references the generator. A different namespace fails generation instead of using a ServiceAccount in another namespace.

## Example Manifest

```yaml
{% include 'generator-webhook.yaml' %}
```

Example `ExternalSecret` that references the Webhook generator using an internal `Secret`:
```yaml
{% include 'generator-webhook-example.yaml' %}
```

This will generate a kubernetes secret with the following values:
```yaml
parameter: test
```
