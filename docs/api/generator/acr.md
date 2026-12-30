
The Azure Container Registry (ACR) generator creates a short-lived refresh or access token for accessing ACR.
The token is generated for a particular ACR registry defined in `spec.registry`.

## Output Keys and Values

| Key      | Description |
| -------- | ----------- |
| username | username for the `docker login` command |
| password | password for the `docker login` command |

## Authentication

You must choose one out of three authentication mechanisms:

- service principal
- managed identity
- workload identity

The generated token will inherit the permissions from the assigned policy. I.e. when you assign a read-only policy all generated tokens will be read-only.
You **must** [assign a Azure RBAC role](https://learn.microsoft.com/en-us/azure/role-based-access-control/role-assignments-steps), such as `AcrPush` or `AcrPull` to the service principal or managed identity in order to be able to authenticate with the Azure container registry API.

You can also use a kubelet managed identity with the default `AcrPull` role to authenticate to the integrated Azure Container Registry.

You can scope tokens to a particular repository using `spec.scope`.

## Audience

By default, the Microsoft Entra ID access token that is exchanged for an ACR token is requested for the Azure Resource Manager audience of the configured `spec.environmentType`.
Some registries require a token for a different audience instead, e.g. the Azure Container Registry audience.
Set `spec.audience` to override the token scope for all authentication methods (service principal, managed identity and workload identity). An audience without the `/.default` suffix is normalized to the full scope:

```yaml
spec:
  audience: "https://containerregistry.azure.net/.default"
```

Use the equivalent audience of your sovereign cloud where applicable.
If `spec.audience` is not set, the current Azure Resource Manager default is used.

## Scope

First, a Microsoft Entra ID access token is obtained with the desired authentication method.
This Microsoft Entra ID access token will be used to authenticate against ACR to issue a refresh token or access token.
If `spec.scope` if it is defined it obtains an ACR access token. If  `spec.scope` is missing it obtains an ACR refresh token:

- access tokens are scoped to a specific repository or action (pull,push)
- refresh tokens can are scoped to whatever policy is attached to the identity that creates the acr refresh token

The Scope grammar is defined in the [Docker Registry spec](https://docs.docker.com/registry/spec/auth/scope/).
Note: You **can not** use wildcards in the scope parameter -- you can match exactly one repository and can define multiple actions like `pull` or `push`.

Example scopes:

```
repository:my-repository:pull,push
repository:my-repository:pull
```

## Example Manifest

```yaml
{% include 'generator-acr.yaml' %}
```

Example `ExternalSecret` that references the ACR generator:

```yaml
{% include 'generator-acr-example.yaml' %}
```

Example using AKS kubelet managed identity to create [Argo CD helm chart repository](https://argo-cd.readthedocs.io/en/latest/operator-manual/declarative-setup/#helm-chart-repositories) secret:

```yaml
{% include 'generator-acr-argocd-helm-repo.yaml' %}
```
