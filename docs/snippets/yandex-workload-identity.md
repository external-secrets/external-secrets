#### Workload identity federation

With [workload identity federation](https://yandex.cloud/en/docs/iam/operations/wlif/setup-wlif), ESO requests a short-lived token
for a Kubernetes service account and exchanges it for an IAM token of a Yandex Cloud service account, so no keys are stored in the cluster.

1. Create a Kubernetes `ServiceAccount`. No pod needs to run under it.
2. Create a Yandex Cloud service account and grant it access to the resources as described below.
3. Create a workload identity federation for the cluster's service account issuer, following the guide for
   [Managed Service for Kubernetes](https://yandex.cloud/en/docs/iam/tutorials/wlif-managed-k8s-integration)
   or [other clusters](https://yandex.cloud/en/docs/iam/tutorials/wlif-k8s-integration).
4. Create a federated credential that links the Yandex Cloud service account to the subject
   `system:serviceaccount:<namespace>:<service-account-name>`.
5. Make sure the ESO controller can create tokens for the Kubernetes service account (`create` on `serviceaccounts/token`).
   The Helm chart grants this by default; to restrict it, see
   [Scoping ServiceAccount Token Creation](../guides/security-best-practices.md#scoping-serviceaccount-token-creation).

Reference both service accounts in the store:

```yaml
auth:
  workloadIdentity:
    yandexCloudServiceAccountID: <yandex-cloud-service-account-id>
    serviceAccountRef:
      name: <kubernetes-service-account-name>
      audiences:
        - <audience-accepted-by-the-federation>
```

For a `SecretStore`, the Kubernetes service account must be in the same namespace as the store.
For a `ClusterSecretStore`, set `serviceAccountRef.namespace` explicitly.

ESO exchanges tokens at `https://auth.yandex.cloud/oauth/token`. To use another endpoint, set the
`YANDEX_TOKEN_EXCHANGE_ENDPOINT` environment variable on the controller, for example through the Helm chart's `extraEnv`.
It applies to all stores. `caProvider` does not apply to this connection, so the endpoint's certificate must be trusted
by the controller's system CA pool.
