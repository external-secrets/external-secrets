GCRAccessToken creates a GCP Access token that can be used to authenticate with GCR in order to pull OCI images. You won't need any extra permissions to request for a token, but the token would only work against a GCR if the token requester (service Account or WI) has the appropriate access

You must specify the `spec.projectID` in which GCR is located.

## Output Keys and Values

| Key        | Description                                                               |
| ---------- | ------------------------------------------------------------------------- |
| username   | username for the `docker login` command.                                  |
| password   | password for the `docker login` command.                                  |
| expiry     | time when token expires in UNIX time (seconds since January 1, 1970 UTC). |

## Authentication

### Workload Identity

Use `spec.auth.workloadIdentity` to point to a Service Account that has Workload Identity enabled.
For details see [GCP Secret Manager](../../provider/google-secrets-manager.md#authentication).

### Workload Identity Federation

Use `spec.auth.workloadIdentityFederation` for clusters outside GKE or when authenticating through an IAM workload identity pool and provider.
For the supported credential sources and the `gcpServiceAccountEmail` impersonation option, see [GCP Secret Manager Workload Identity Federation](../../provider/google-secrets-manager.md#workload-identity-federation).

### Token lifetime and refresh

The generator does not schedule regeneration from the token expiry. The referencing `ExternalSecret` refreshes it according to `spec.refreshInterval`.

With Workload Identity Federation and no `gcpServiceAccountEmail` impersonation, the emitted token cannot outlive the projected Kubernetes service account token. ESO currently requests that token with a 15-minute TTL, so set `refreshInterval` safely below 15 minutes for this authentication mode. With service account impersonation, Google can issue a longer-lived access token; choose the interval for the actual authentication mode and environment.

### GCP Service Account

Use `spec.auth.secretRef` to point to a Secret that contains a GCP Service Account.
For details see [GCP Secret Manager](../../provider/google-secrets-manager.md#authentication).

## Example Manifest

```yaml
{% include 'generator-gcr.yaml' %}
```

Example `ExternalSecret` that references the GCR generator:
```yaml
{% include 'generator-gcr-example.yaml' %}
```
