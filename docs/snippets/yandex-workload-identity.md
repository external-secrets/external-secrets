#### Workload identity federation

With workload identity federation (WLIF), ESO obtains a short-lived JWT for a Kubernetes ServiceAccount,
exchanges it for an IAM token of a Yandex Cloud service account, and uses that IAM token to read the
external secret or certificate. ESO handles token requests and renewal. This method works with
Managed Service for Kubernetes and with Kubernetes clusters outside Yandex Cloud, without storing
a cloud service account key in a Kubernetes Secret.

Install a controller image and CRDs that both support `auth.workloadIdentity`. The commands below use your
current Kubernetes context and the folder configured in your `yc` profile. The account running `yc`
needs permission to create the cloud resources, link the service account to the federation, and
assign access to the secret or certificate. The cluster must support the Kubernetes TokenRequest API
and ServiceAccount issuer discovery. See the [federation setup prerequisites](https://yandex.cloud/en/docs/iam/operations/wlif/setup-wlif).

##### 1. Create a Yandex Cloud service account

[Create a Yandex Cloud service account](https://yandex.cloud/en/docs/iam/operations/sa/create),
or use an existing one, to read the secret or certificate. Save its ID for the authentication
setup and resource permissions below.

##### 2. Configure authentication

Create or reuse a Yandex Cloud workload identity federation for your Kubernetes
cluster. Follow the guide for
[Managed Service for Kubernetes](https://yandex.cloud/en/docs/iam/tutorials/wlif-managed-k8s-integration)
or [other Kubernetes clusters](https://yandex.cloud/en/docs/iam/tutorials/wlif-k8s-integration).

Configure the federation with your cluster's token issuer and signing keys.
Its accepted audiences must include the value requested by ESO through
`serviceAccountRef.audiences`. These examples use `yc-sts`; when reusing a
federation, use an audience it already accepts.

The example uses the Kubernetes ServiceAccount `payments/eso-reader`, which you will create
in step 3. Use its namespace and name in the subject below.

[Create a federated credential](https://yandex.cloud/en/docs/iam/operations/wlif/setup-wlif)
for the service account from step 1 with the following values:

- Service account: the same Yandex Cloud service account ID.
- Federation: the ID of the federation configured above.
- Subject (`sub`): `system:serviceaccount:payments:eso-reader`.

This credential allows the Kubernetes identity to obtain tokens for that cloud account. Resource access is granted
separately in [Creating external secret](#creating-external-secret).

##### 3. Create the Kubernetes resources

The examples use the existing namespace `payments`. Save the following as `service-account.yaml`:

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: eso-reader
  namespace: payments
```

Create the identity whose JWT ESO will request:

```bash
kubectl apply -f service-account.yaml
```

ESO uses its own controller ServiceAccount to request a token for `payments/eso-reader` through
the Kubernetes TokenRequest API. The controller must have permission to create tokens for this
ServiceAccount. Kubernetes sets the token's subject to `system:serviceaccount:payments:eso-reader`;
its namespace and name must match the subject configured in step 2. No Pod needs to run as `eso-reader`.

The controller's Kubernetes ServiceAccount needs `create` on `serviceaccounts/token` for
`payments/eso-reader`. The Helm chart grants this permission by default when both `rbac.create`
and `rbac.serviceAccountTokenCreate` are `true`.

For custom or restricted RBAC, follow
[Scoping ServiceAccount Token Creation](../guides/security-best-practices.md#scoping-serviceaccount-token-creation).
Use `eso-reader` as the target ServiceAccount and `payments` as its namespace, and bind the role
to the ESO controller's ServiceAccount.
