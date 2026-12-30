ECRAuthorizationTokenSpec uses the GetAuthorizationToken API to retrieve an authorization token.
The authorization token is valid for 12 hours. For more information, see [registry authentication](https://docs.aws.amazon.com/AmazonECR/latest/userguide/Registries.html#registry_auth) in the Amazon Elastic Container Registry User Guide.


By default the generator requests a *regional* token. Set `spec.tokenType: global` to request a
[global token](https://aws.amazon.com/about-aws/whats-new/2026/11/global-authentication-amazon-ecr/)
from the AWS Sign-In `CreateBearerToken` API instead. A global token works for every ECR private registry in the AWS partition and
its lifetime is set with `spec.duration` (5 minutes to 12 hours, 12 hours when unset).

## Output Keys and Values

| Key            | Description                                                                       |
| -------------- | --------------------------------------------------------------------------------- |
| username       | username for the `docker login` command.                                          |
| password       | password for the `docker login` command.                                          |
| proxy_endpoint | The registry URL to use for this authorization token in a `docker login` command. Not set for global tokens, which are not tied to a registry: use `{account}.dkr.ecr.{region}.amazonaws.com`. |
| expires_at     | time when token expires in UNIX time (seconds since January 1, 1970 UTC).         |

## Authentication

You can choose from these authentication mechanisms:

* static credentials using `spec.auth.secretRef`
* point to an IRSA Service Account with `spec.auth.jwt`
* use credentials from the [SDK default credentials chain](https://docs.aws.amazon.com/sdk-for-java/v1/developer-guide/credentials.html#credentials-default) from the controller environment (includes [EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html) when the External Secrets controller ServiceAccount is associated with a Pod Identity)

If `spec.role` is set, ESO assumes that role using whatever controller credentials are already available (Pod Identity, IRSA on the controller ServiceAccount, or static keys). You do **not** need `spec.auth.jwt` for Pod Identity.

### AWS Pod Identity

Configure [EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html) on the External Secrets controller ServiceAccount, then omit `spec.auth`. Optionally set `spec.role` to a workload role that the controller identity can assume:

```yaml
apiVersion: generators.external-secrets.io/v1alpha1
kind: ECRAuthorizationToken
metadata:
  name: ecr-gen
spec:
  region: eu-west-1
  # optional: assume this role using the controller's Pod Identity
  role: "arn:aws:iam::111122223333:role/ecr-token-role"
```

## Global tokens

```yaml
{% include 'generator-ecr-global.yaml' %}
```

* `tokenType` is `regional` (default, existing behaviour) or `global`. `global` is not supported with `scope: public`.
* `duration` is only valid with `global`, between `5m` and `12h`. The generator is typically re-run by the `ExternalSecret` `refreshInterval` or by the consuming resource, so choose a duration that comfortably exceeds how often the token is refreshed.
* `spec.region` is the region used for the Sign-In call. The resulting token is valid for registries in any region of the partition.
* The identity used (after `spec.role`, if set) needs `signin:CreateBearerToken` on `arn:aws:signin:*:*:service-principal/ecr.amazonaws.com`, plus the usual ECR permissions for the pushes or pulls themselves. The token carries no extra ECR permissions.
* The output has the same `username` (`AWS`), `password` and `expires_at` keys as regional tokens, without `proxy_endpoint`.

## Example Manifest

```yaml
{% include 'generator-ecr.yaml' %}
```

Example `ExternalSecret` that references the ECR generator:
```yaml
{% include 'generator-ecr-example.yaml' %}
```
