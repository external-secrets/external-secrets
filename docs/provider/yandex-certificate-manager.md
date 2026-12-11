## Yandex Certificate Manager

External Secrets Operator integrates with [Yandex Certificate Manager](https://yandex.cloud/en/docs/certificate-manager/)
for secret management.

### Prerequisites

* [External Secrets Operator installed](../introduction/getting-started.md#installing-with-helm)
* [Yandex.Cloud CLI installed](https://yandex.cloud/en/docs/cli/quickstart)

The examples use an existing Kubernetes namespace named `payments`. The setup commands also require `kubectl`.

### Authentication

Choose the authentication method that matches your installation:

| Method | Store configuration | When to use it |
| --- | --- | --- |
| [Workload identity federation](#workload-identity-federation) | `auth.workloadIdentity` | Authenticate with a Kubernetes ServiceAccount linked to a Yandex Cloud service account, using short-lived tokens |
| [Authorized key](#authorized-key) | `auth.authorizedKeySecretRef` | Authenticate with a cloud service account key stored in a Kubernetes Secret |
| [Instance service account](#instance-service-account) | `auth: {}` | Use the cloud service account available through the instance metadata service |

Configure only one authentication method in each Store.

--8<-- "snippets/yandex-workload-identity.md"

##### 4. Create the SecretStore

Save this manifest as `secret-store.yaml`. Set `yandexCloudServiceAccountID` to the cloud service
account ID from step 1. Use the audience configured in step 2 and the Kubernetes ServiceAccount
created in step 3.

| Store field | Value in this example | Purpose |
| --- | --- | --- |
| `yandexCloudServiceAccountID` | ID of the Yandex Cloud service account | Cloud account used to read secrets or certificates |
| `serviceAccountRef.name` | `eso-reader` | Kubernetes identity whose JWT is exchanged |
| `serviceAccountRef.namespace` | `payments`, required for `ClusterSecretStore` | Namespace of the Kubernetes ServiceAccount |
| `serviceAccountRef.audiences` | `[yc-sts]` | JWT audience accepted by the federation |

The token exchange request has a separate `audience` parameter: ESO sets it to
`yandexCloudServiceAccountID` to select the cloud service account whose IAM token it requests.
See the [token exchange parameters](https://yandex.cloud/en/docs/iam/operations/wlif/setup-wlif).

```yaml
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: secret-store
  namespace: payments
spec:
  provider:
    yandexcertificatemanager:
      auth:
        workloadIdentity:
          yandexCloudServiceAccountID: "<yandex-cloud-service-account-id>"
          serviceAccountRef:
            name: eso-reader
            audiences:
              - yc-sts
```

Apply the Store:

```bash
kubectl apply -f secret-store.yaml
```

For a `SecretStore`, the referenced ServiceAccount must be in the same namespace as the Store.
For a `ClusterSecretStore`, specify the ServiceAccount's namespace in `serviceAccountRef.namespace`.

To use this example with a `ClusterSecretStore`, set `kind: ClusterSecretStore`, omit
`metadata.namespace`, and set `serviceAccountRef.namespace: payments`. In the ExternalSecret,
set `spec.secretStoreRef.kind: ClusterSecretStore` and keep `metadata.namespace: payments`.

Continue with [Creating external secret](#creating-external-secret) to grant the cloud account
access to the resource and synchronize it. A successful token exchange alone does not grant resource access.

#### Authorized key

With an [authorized key](https://yandex.cloud/en/docs/iam/concepts/authorization/key), ESO reads
the cloud service account key from a Kubernetes Secret and uses it to obtain an IAM token.

##### 1. Create a Yandex Cloud service account

[Create a Yandex Cloud service account](https://yandex.cloud/en/docs/iam/operations/sa/create),
or use an existing one, to read the secret or certificate. Save its ID for the authentication
setup and resource permissions below.

##### 2. Configure authentication

[Create an authorized key](https://yandex.cloud/en/docs/iam/operations/authentication/manage-authorized-keys)
for the service account from step 1. Download or save the complete JSON key file, including the
private key, as `authorized-key.json`.

##### 3. Create the Kubernetes resources

Create a Secret named `yc-auth` in the existing namespace `payments`, storing the JSON file
under the `authorized-key` key:

```bash
kubectl -n payments create secret generic yc-auth \
  --from-file=authorized-key=authorized-key.json
```

##### 4. Create the SecretStore

Save this manifest as `secret-store.yaml`. Reference the Secret and key created in step 3:

```yaml
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: secret-store
  namespace: payments
spec:
  provider:
    yandexcertificatemanager:
      auth:
        authorizedKeySecretRef:
          name: yc-auth
          key: authorized-key
```

Apply the Store:

```bash
kubectl apply -f secret-store.yaml
```

For a `SecretStore`, the referenced Secret must be in the same namespace as the Store.
For a `ClusterSecretStore`, specify the Secret's namespace in `authorizedKeySecretRef.namespace`.

To use this example with a `ClusterSecretStore`, set `kind: ClusterSecretStore`, omit
`metadata.namespace`, and set `authorizedKeySecretRef.namespace: payments`. In the ExternalSecret,
set `spec.secretStoreRef.kind: ClusterSecretStore` and keep `metadata.namespace: payments`.

Continue with [Creating external secret](#creating-external-secret) to grant the cloud account
access to the resource and synchronize it. A successful token exchange alone does not grant resource access.

#### Instance service account

If the ESO controller can access the Yandex Cloud instance metadata service, it can use the service
account attached to that instance. Set `auth: {}` under `spec.provider.yandexcertificatemanager` and grant that
cloud account access to the resource as described below.

### Creating external secret

The following steps apply to all three authentication methods. For WLIF, grant access to the cloud
service account whose ID is set in `auth.workloadIdentity.yandexCloudServiceAccountID`.

To make External Secrets Operator sync a k8s secret with a Certificate Manager certificate:

* Create a Certificate Manager certificate (follow
  [the instructions](https://yandex.cloud/en/docs/certificate-manager/operations/)), if not already created.
* Assign the [`certificate-manager.certificates.downloader`](https://yandex.cloud/en/docs/certificate-manager/security/#roles-list) role
  for accessing the certificate content to the service account used for authentication (replace `<certificate-id>` with your certificate ID):
```bash
yc cm certificate add-access-binding \
  --id "<certificate-id>" \
  --service-account-id "<yandex-cloud-service-account-id>" \
  --role certificate-manager.certificates.downloader
```
Run the following command to ensure that the correct access binding has been added:
```bash
yc cm certificate list-access-bindings --id "<certificate-id>"
```
* Create an [ExternalSecret](../api/externalsecret.md) pointing to `secret-store` and the certificate in Certificate Manager:
```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: external-secret
  namespace: payments
spec:
  refreshInterval: 1h0m0s
  secretStoreRef:
    name: secret-store
    kind: SecretStore
  target:
    name: k8s-secret # the target k8s secret name
    template:
      type: kubernetes.io/tls
  data:
    - secretKey: tls.crt # the target k8s secret key
      remoteRef:
        key: "<certificate-id>" # the Certificate Manager certificate ID
        property: chain
    - secretKey: tls.key # the target k8s secret key
      remoteRef:
        key: "<certificate-id>" # the same certificate ID
        property: privateKey
```
The example uses the default lookup by ID. To look up a certificate by name, set
`spec.provider.yandexcertificatemanager.fetching.byName.folderID` in the Store and use the
certificate's name in `remoteRef.key`. This option works with all authentication methods.

The following property values are possible:

* `chain` – to fetch PEM-encoded certificate chain
* `privateKey` – to fetch PEM-encoded private key
* `chainAndPrivateKey` or missing property – to fetch both chain and private key

The operator writes the certificate chain and private key to `tls.crt` and `tls.key` in
`k8s-secret`, a Kubernetes Secret of type `kubernetes.io/tls`.

--8<-- "snippets/yandex-workload-identity-verification.md"

--8<-- "snippets/yandex-workload-identity-endpoints.md"
