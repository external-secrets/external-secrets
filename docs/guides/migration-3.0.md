# Migration guide for 3.0 release

Release 3.0 removes the `external-secrets.io/v1beta1` API version from the `ExternalSecret`, `ClusterExternalSecret`, `SecretStore` and `ClusterSecretStore` CRDs. `v1` is the only version left for these kinds. The Go package `apis/externalsecrets/v1beta1` is removed with it. So is the Helm value `crds.unsafeServeV1Beta1`: the 3.0 chart fails to install while that value is still `true`.

Up to 2.x the CRDs still listed `v1beta1`, so the Kubernetes API server could read objects that etcd holds in that version. With the 3.0 CRDs it cannot. Check every cluster **before** you upgrade:

1. [Find out which case applies to you](#which-case-applies-to-you).
2. If `v1beta1` is still served, [move every client to `v1`](#if-you-were-still-serving-v1beta1) and remove `crds.unsafeServeV1Beta1` from your values.
3. If `v1beta1` is still listed in `status.storedVersions`, [migrate the stored objects](#if-you-were-not-serving-v1beta1-but-etcd-still-holds-v1beta1-objects).
4. Upgrade to 3.0.

Steps 2 and 3 are done on your current 2.x release.

Release 3.0 also changes TLS settings. Check the [TLS changes](#tls-changes) before you upgrade.

## History of v1beta1

| Release | Change |
|---------|--------|
| v0.16.0 | `v1` is introduced. New and updated objects are persisted in etcd as `v1`. |
| v0.17.0 | `v1beta1` is deprecated and no longer served. |
| v1.3.0  | The Helm value `crds.unsafeServeV1Beta1` is added to serve `v1beta1` again for a limited time. |
| 3.0     | `v1beta1` and `crds.unsafeServeV1Beta1` are removed. The chart fails to install while the value is still `true`. |

## Which case applies to you

Run this against each cluster:

```bash
for crd in externalsecrets clusterexternalsecrets secretstores clustersecretstores; do
  kubectl get crd "${crd}.external-secrets.io" \
    -o jsonpath='{.metadata.name}{"\n"}{range .spec.versions[*]}  {.name}{" served="}{.served}{" storage="}{.storage}{"\n"}{end}  storedVersions={.status.storedVersions}{"\n"}'
done
```

Example output for one CRD:

```
externalsecrets.external-secrets.io
  v1 served=true storage=true
  v1beta1 served=false storage=false
  storedVersions=["v1beta1","v1"]
```

| What you see | What it means |
|--------------|---------------|
| `v1beta1 served=true` | Clients can still use `v1beta1`. Read [If you were still serving v1beta1](#if-you-were-still-serving-v1beta1). |
| `storedVersions` contains `v1beta1` | etcd may still hold objects in `v1beta1`. Read [If you were not serving v1beta1, but etcd still holds v1beta1 objects](#if-you-were-not-serving-v1beta1-but-etcd-still-holds-v1beta1-objects). |
| Neither | Nothing to do. Upgrade to 3.0. |

Both cases can apply to the same cluster. `v1` must have `storage=true`: if it does not, you run a release older than v0.16.0 and must upgrade to 2.x first.

## If you were still serving v1beta1

This is your case if you installed the chart with `crds.unsafeServeV1Beta1: true`.

### What happens when you upgrade to 3.0

The chart refuses to install while `crds.unsafeServeV1Beta1` is `true`. Helm stops before anything is applied:

```
Error: UPGRADE FAILED: execution error at (external-secrets/templates/deployment.yaml:1:4): crds.unsafeServeV1Beta1 was removed in 3.0: v1beta1 can no longer be served. Remove this value and read https://external-secrets.io/latest/guides/migration-3.0/ before upgrading.
```

Nothing brings `v1beta1` back: the value has to be removed. Once it is, and the upgrade goes through:

* Existing objects are not deleted. They stay available as `v1` and the controller keeps reconciling them.
* Every request that names `v1beta1` fails. This covers `kubectl apply` of a `v1beta1` manifest, GitOps tools that sync `v1beta1` manifests, and any program that calls the `v1beta1` API:

    ```
    error: resource mapping not found for name: "my-secret" namespace: "default" from "es.yaml": no matches for kind "ExternalSecret" in version "external-secrets.io/v1beta1"
    ensure CRDs are installed first
    ```

* A Helm release whose last deployed manifest contains a `v1beta1` object can no longer be upgraded or uninstalled. This is true even when the new chart version uses `v1`, because Helm first reads the manifest of the previous revision:

    ```
    Error: UPGRADE FAILED: unable to build kubernetes objects from current release manifest: resource mapping not found for name: "my-secret" namespace: "" from "": no matches for kind "ExternalSecret" in version "external-secrets.io/v1beta1"
    ensure CRDs are installed first
    ```

### What to do before you upgrade

1. Find what still uses `v1beta1`.

    In your manifests:

    ```bash
    grep -rn 'external-secrets.io/v1beta1' <path-to-your-manifests>
    ```

    In your Helm releases:

    ```bash
    helm list --all-namespaces -o json | jq -r '.[] | "\(.namespace) \(.name)"' | while read -r ns name; do
      helm get manifest -n "$ns" "$name" | grep -q 'external-secrets.io/v1beta1' && echo "$ns/$name"
    done
    ```

    In live traffic. The API server exposes one metric line per resource that received a `v1beta1` request since that API server started:

    ```bash
    kubectl get --raw /metrics | grep apiserver_requested_deprecated_apis | grep external-secrets.io
    ```

2. Change `apiVersion: external-secrets.io/v1beta1` to `apiVersion: external-secrets.io/v1`. Every `v1beta1` field exists in `v1`, with one exception: the `alibaba` and `device42` providers of `SecretStore` and `ClusterSecretStore` do not exist in `v1`. Check a converted manifest against the cluster with:

    ```bash
    kubectl apply --dry-run=server -f <file>
    ```

3. Roll the converted manifests out while `v1beta1` is still served. For Helm releases, this means one `helm upgrade` with the `v1` manifests on your current 2.x release.
4. Set `crds.unsafeServeV1Beta1: false` on your current 2.x release, or remove the value. Clients then see what they will see with 3.0, and you can still revert the value if something was missed.

If a Helm release is already stuck after the upgrade, follow the Helm documentation on [updating API versions of a release manifest](https://helm.sh/docs/topics/kubernetes_apis/#updating-api-versions-of-a-release-manifest).

Then continue with the next section: a cluster that served `v1beta1` usually lists it in `status.storedVersions` too.

## If you were not serving v1beta1, but etcd still holds v1beta1 objects

Kubernetes persists an object in the version that was the storage version at the time of its last write. Before v0.16.0 that was `v1beta1`. An object that was not written since is still held in etcd as `v1beta1`, although the API returns it as `v1`.

For each CRD, the API server records the versions that etcd may hold in `status.storedVersions`. It never removes an entry on its own. A cluster first installed before v0.16.0 therefore lists `v1beta1` until someone removes it, whether such objects are left or not.

### What happens when you upgrade to 3.0

The API server refuses a CRD that drops a version listed in `status.storedVersions`:

```
The CustomResourceDefinition "externalsecrets.external-secrets.io" is invalid: status.storedVersions[0]: Invalid value: "v1beta1": missing from spec.versions; v1beta1 was previously a storage version, and must remain in spec.versions until a storage migration ensures no data remains persisted in v1beta1 and removes v1beta1 from status.storedVersions
```

Older Kubernetes versions word it as `must appear in spec.versions`.

* The CRD keeps its 2.x definition. No object is lost and all of them stay readable.
* Helm v3 marks the release as `failed`, but still applies the other resources of the chart. The 3.0 controller then runs against the 2.x CRDs.

To repair, migrate the stored objects as described below and run the upgrade again.

!!! danger "Do not work around this error"
    **Do not delete the CRDs to recreate them.** Deleting a CRD deletes every object of that kind, and the Secrets they own are garbage collected.

    **Do not remove `v1beta1` from `status.storedVersions` before the objects are rewritten.** The API server then accepts the 3.0 CRD, and every object that etcd still holds as `v1beta1` becomes unreadable:

    ```
    Error from server: request to convert CR from an invalid group/version: external-secrets.io/v1beta1
    ```

    One such object is enough to fail every list of that kind, which the controller depends on. Such objects can not be deleted either. If this happened to you, apply the 2.x CRDs again: the objects become readable again. Then migrate the stored objects.

### Check for remnants

`status.storedVersions` tells you that `v1beta1` objects **may** be left, not which ones: the Kubernetes API returns every object as `v1`. Only etcd shows the persisted version.

If you can reach etcd, count the objects per persisted version:

```bash
etcdctl get --prefix /registry/external-secrets.io/ --print-value-only \
  | jq -r '"\(.apiVersion) \(.kind)"' | sort | uniq -c
```

```
   1204 external-secrets.io/v1 ExternalSecret
     37 external-secrets.io/v1beta1 ExternalSecret
     12 external-secrets.io/v1 SecretStore
      3 external-secrets.io/v1alpha1 PushSecret
```

Every line with `v1beta1` is a remnant. `v1alpha1` lines for `PushSecret` and `ClusterPushSecret` are expected. `/registry` is the default key prefix of the API server; this check does not work when these resources are encrypted at rest.

If you can not reach etcd, as on most managed clusters, skip this check and migrate. The migration is safe to run when there is nothing left to migrate.

### Migrate the stored objects

Every write through the API persists the object in the current storage version, `v1`. Write each object back unchanged:

```bash
for kind in externalsecrets clusterexternalsecrets secretstores clustersecretstores; do
  kubectl get "${kind}.external-secrets.io" --all-namespaces -o json | kubectl replace -f -
done
```

* The spec does not change, so `metadata.generation` stays the same. The controller still reconciles each object once.
* `Error from server (Conflict): ... the object has been modified` means that something else wrote the object in between. That write persisted it as `v1`, so the error can be ignored. The other objects are still processed.
* The webhook of External Secrets Operator must be reachable, as for any other write.

Kubernetes documents other ways to do this in [Upgrade existing objects to a new stored version](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definition-versioning/#upgrade-existing-objects-to-a-new-stored-version).

Then tell the API server that `v1beta1` is gone. This needs kubectl v1.24 or later:

```bash
for crd in externalsecrets clusterexternalsecrets secretstores clustersecretstores; do
  kubectl patch crd "${crd}.external-secrets.io" --subresource=status --type=merge \
    -p '{"status":{"storedVersions":["v1"]}}'
done
```

Run the command of [Which case applies to you](#which-case-applies-to-you) again. Every CRD must now show `storedVersions=["v1"]`. You can upgrade to 3.0.

## TLS changes

This section covers the TLS changes in ESO 3.0. The controller, webhook, and certcontroller now share TLS configuration and validation. Unset TLS settings use the defaults of the Go toolchain used to build ESO rather than an ESO-maintained security profile.

**Using Go's default minimum is not itself a new behavior.** The breaking changes are rejecting explicit TLS 1.0/1.1 minimums and validating custom HTTP/2 cipher lists before starting a TLS listener.

### Which connections are affected?

- The webhook HTTPS listener, which always uses TLS.
- The controller, webhook, and certcontroller metrics listeners when `--metrics-secure=true`.

These changes do **not** enable HTTPS for metrics automatically. There are no CRD or stored Secret migrations associated with this TLS cleanup, only a deployer configuration change.

### Minimum TLS version

| Configuration | ESO 3.0 behavior | Required action |
| --- | --- | --- |
| Minimum omitted or empty | Uses Go's default minimum, currently TLS 1.2. | None. |
| Explicit `1.2` or `1.3` | Remains supported as a user override. | Keep it if your security policy requires an explicit minimum; otherwise remove it to follow Go defaults. |
| Explicit `1.0` or `1.1` | The component fails startup when configuring a TLS listener. | Remove the override or replace it with `1.2` or `1.3`. Upgrade clients that cannot use TLS 1.2 or newer. |

An unset minimum does not force TLS 1.3: Go can negotiate TLS 1.2 or TLS 1.3 with a compatible client. Future ESO builds can inherit changes to Go's defaults. There is no legacy TLS compatibility flag.

#### Helm installations

Check all three minimum-version settings:

- `tls.minVersion`: the global setting.
- `webhook.tls.minVersion`: the webhook override.
- `certController.tls.minVersion`: the certcontroller override.

To follow Go's default minimum for every component:

```yaml
tls:
  minVersion: ""
webhook:
  tls:
    minVersion: ""
certController:
  tls:
    minVersion: ""
```

An empty component override inherits the global value; it does not bypass a nonempty global minimum. Check `extraArgs`, `webhook.extraArgs`, and `certController.extraArgs` too, and remove any legacy `tls-min-version` arguments. Updating only the global value does not fix a legacy component override.

#### Manifests and CLI installations

Remove `--tls-min-version=1.0` and `--tls-min-version=1.1` from container arguments. Either omit the flag to use Go defaults or explicitly select `--tls-min-version=1.2` or `--tls-min-version=1.3`.

Before selecting TLS 1.3 only, verify that every connecting client supports it, including the Kubernetes API server for webhook requests and monitoring clients for HTTPS metrics.

### HTTP/2 with custom cipher suites

HTTP/2 remains disabled by default. A new startup check applies when all of the following are true:

1. HTTP/2 is enabled with `--enable-http2=true` (Helm: `enableHTTP2: true`).
2. A custom cipher list is configured through `--tls-ciphers` or the corresponding Helm `tls.ciphers` setting or component override.
3. The minimum version is unset or explicitly `1.2`.

The cipher list must include at least one of:

- `TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256`
- `TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256`

A list lacking both is now rejected at startup, even if an earlier ESO version could start with it. To migrate, choose one of these approaches:

- Remove the custom cipher list to use Go defaults. For Helm, check `tls.ciphers`, `webhook.tls.ciphers`, `certController.tls.ciphers`, and any `extraArgs` overrides.
- Include a required suite compatible with the listener's certificate and your security policy.
- Require TLS 1.3 with `--tls-min-version=1.3`, after verifying client compatibility. Go selects TLS 1.3 cipher suites automatically, so `--tls-ciphers` does not control them.

Go's insecure cipher suites remain unsupported. If a cipher name is rejected, choose from [`tls.CipherSuites()`](https://pkg.go.dev/crypto/tls#CipherSuites) or use Go defaults.

### Curve preferences and Go integrations

Existing curve names, P-curve aliases, and supported decimal CurveIDs remain accepted. Blank entries are ignored. You do not need to rewrite these settings for the centralization. An unset `--tls-curve-preferences` uses Go's default key exchanges; Go determines preference order even when a list is supplied.

For Go integrations, the exported `runtime/esutils.ParseCurvePreferences` helper has been removed. Command-line TLS parsing now lives inside the controller command. Integrations that imported that helper must configure their own `tls.Config.CurvePreferences`, using `crypto/tls` constants where possible.

### Provider client TLS defaults

Provider clients no longer explicitly set `MinVersion: tls.VersionTLS12` where it duplicates Go's or the SDK's default. With the current Go toolchain, the default minimum remains TLS 1.2, so this cleanup requires no provider configuration changes. Future builds can inherit stricter defaults rather than retaining a hardcoded TLS 1.2 minimum.

Custom CA bundles, client certificates, certificate-verification options, proxies, and HTTP/2 settings are preserved. Empty TLS configuration objects are retained where removing them could change HTTP/2 negotiation. Explicit stricter requirements, such as Cloud.ru's TLS 1.3 minimum, are unchanged.

The serving TLS flags described above do not configure outbound provider clients. OIDC token-exchange code and the shared HTTP transport helper are unchanged by this provider cleanup.

### Upgrade checklist

1. Inspect rendered arguments for all three deployments, not just the global Helm values.
2. Remove or replace TLS 1.0/1.1 minimums and resolve any HTTP/2 cipher-list incompatibilities before upgrading.
3. Confirm that webhook and HTTPS metrics clients support the resulting TLS settings.
4. After rollout, check startup logs, webhook admission requests, and HTTPS metrics scrapes. Invalid TLS settings can prevent an affected component from starting.

See the [serving TLS policy](../api/controller-options.md#serving-tls-policy) for the supported configuration.
