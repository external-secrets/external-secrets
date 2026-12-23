The Grafana generator creates short-lived [Grafana Service Account Tokens](https://grafana.com/docs/grafana/latest/administration/service-accounts/).
It creates or reuses a Grafana service account (not a Kubernetes ServiceAccount) and generates a new API token for it.
When the ExternalSecret is deleted, the generated token is cleaned up automatically. Note that the Grafana service account itself is not deleted.

!!! note
    The controller should have `--enable-generator-state` set to `true` (the default) for this provider. Running it without state is not supported and can lead to token persisting in grafana. See also the section `GeneratorState create failure behavior`.

## Authentication

You can authenticate against the Grafana instance using either a service account token or basic auth credentials.
The credentials must have sufficient permissions to create service accounts and tokens.
See the [Grafana RBAC documentation](https://grafana.com/docs/grafana/latest/administration/roles-and-permissions/access-control/rbac-fixed-basic-role-definitions/) for details on required roles.

Secret references on this generator (`auth.token`, `auth.basic.password`, `urlFrom`) have no namespace field. They are always resolved in the namespace of the ExternalSecret or PushSecret that uses the generator. That is also true when the spec lives on a ClusterGenerator: two namespaces can talk to different Grafana instances if their local Secrets differ.

## Output Keys

The generator produces two keys:

| Key     | Description                                |
|---------|--------------------------------------------|
| `login` | The login name of the created Grafana service account |
| `token` | The generated Grafana service account token         |

## GeneratorState create failure behavior

!!! note
    Read more details about RBAC of `GeneratorState` in [GeneratorState is an admin resource](../../guides/security-best-practices.md#generatorstate-is-an-admin-resource)

The controller needs full access to `generatorstates` , which the Helm chart grants. If it is not allowed to create them, the token is created in Grafana but not recorded in state:

- The token is never deleted, and every retry or refresh creates another one. They only expire if `spec.serviceAccount.secondsToLive` is set.
- An `ExternalSecret` reports the error in its status and does not update its target Secret.
- A `PushSecret` only logs the error and still pushes the token.

## Example Manifests

Regardless of the authentication method, the credentials (token or user) must have permissions to manage service accounts and tokens in Grafana.
The simplest approach is to use the `Admin` role.
Alternatively, with Grafana's [fine-grained RBAC](https://grafana.com/docs/grafana/latest/administration/roles-and-permissions/access-control/), you can grant a non-Admin role the following permissions: `serviceaccounts:read`, `serviceaccounts:write`, `serviceaccounts.tokens:write`, and `serviceaccounts.tokens:delete`.

### Using Token Auth

Use a Grafana [Service Account Token](https://grafana.com/docs/grafana/latest/administration/service-accounts/#service-account-tokens) stored in a Kubernetes Secret, referenced via `spec.auth.token`.

```yaml
{% include 'generator-grafana.yaml' %}
```

### Using a URL from a Secret

When the Grafana URL is stored next to the token, use `urlFrom` instead of `url`. Exactly one of `url` or `urlFrom` must be set. `urlFrom` uses the same namespace rules as `auth.token` (see [Authentication](#authentication)). The resolved URL is stored in the `GeneratorState`, so tokens are cleaned up on the instance that issued them even if the Secret changes. Do not put credentials in the URL.

```yaml
{% include 'generator-grafana-urlfrom.yaml' %}
```

### Using Basic Auth

Use a Grafana user's username and password. The password is stored in a Kubernetes Secret and referenced via `spec.auth.basic.password`, while the username is set directly in the spec.

```yaml
{% include 'generator-grafana-basicauth.yaml' %}
```

### Example ExternalSecret

An `ExternalSecret` that references the Grafana generator:

```yaml
{% include 'generator-grafana-example.yaml' %}
```
