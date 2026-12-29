# Migration guide for 3.0 release

Big items are:

- Removal of v1beta1
- Removal of finalizers on namespaces
- Changes in TLS settings. Check the [TLS changes](#tls-changes) before you upgrade.
- The Kubernetes `edit` and `admin` roles lose write access to stores and generators. Check the [RBAC changes](#rbac-changes-for-your-users) before you upgrade.

## tl;dr: for v1beta1

Check every cluster **before** you upgrade:

1. [Find out which case applies to you](#which-case-applies-to-you).
2. If `v1beta1` is still served, [move every client to `v1`](#if-you-were-still-serving-v1beta1) and remove `crds.unsafeServeV1Beta1` from your values.
3. If `v1beta1` is still listed in `status.storedVersions`, [migrate the stored objects](#if-you-were-not-serving-v1beta1-but-etcd-still-holds-v1beta1-objects).
4. Upgrade to 3.0.

Steps 2 and 3 are done on your current 2.x release.

## tl;dr: for finalizers on namespaces

If your ESO controller processes `ClusterExternalSecret`s (`processClusterExternalSecret` to true and `scopedRBAC` to false, which are the defaults), you have nothing to do: We automatically clean up the finalizers.
Otherwise nothing is cleaned up, you have to cleanup manually. See also [cleanup-finalizers-explained](#cleanup-finalizers-explained).

## tl;dr: for the RBAC of your users

The Kubernetes `edit` and `admin` roles keep write access to `ExternalSecret` and `PushSecret` only.
If a user or a tool with one of these roles also writes `SecretStore`s or generators, it is denied after the upgrade: [grant it access again](#grant-access-again) before you upgrade.

## v1beta1 removal

### History of v1beta1

Release 3.0 finally removes the `external-secrets.io/v1beta1` API version from the `ExternalSecret`, `ClusterExternalSecret`, `SecretStore` and `ClusterSecretStore` CRDs.
`v1` is the only version left for these kinds. The Go package `apis/externalsecrets/v1beta1` is removed with it.
So is the Helm value `crds.unsafeServeV1Beta1`: the 3.0 chart fails to install while that value is still `true`.

| Release | Change |
|---------|--------|
| v0.16.0 | `v1` is introduced. New and updated objects are persisted in etcd as `v1`. |
| v0.17.0 | `v1beta1` is deprecated and no longer served. |
| v1.3.0  | The Helm value `crds.unsafeServeV1Beta1` is added to serve `v1beta1` again for a limited time. |
| 3.0     | `v1beta1` and `crds.unsafeServeV1Beta1` are removed. |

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

### If you were still serving v1beta1

This is your case if you installed the chart with `crds.unsafeServeV1Beta1: true`.

#### What happens when you upgrade to 3.0 on this v1beta1 case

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

#### What to do before you upgrade in this case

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

### If you were not serving v1beta1, but etcd still holds v1beta1 objects

Kubernetes persists an object in the version that was the storage version at the time of its last write. Before v0.16.0 that was `v1beta1`. An object that was not written since is still held in etcd as `v1beta1`, although the API returns it as `v1`.

For each CRD, the API server records the versions that etcd may hold in `status.storedVersions`. It never removes an entry on its own. A cluster first installed before v0.16.0 therefore lists `v1beta1` until someone removes it, whether such objects are left or not.

#### What happens when you upgrade to 3.0 in this case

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

#### Check for remnants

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

#### Migrate the stored objects

Every write through the API persists the object in the current storage version, `v1`. Send each object an empty patch:

```bash
for kind in externalsecrets clusterexternalsecrets secretstores clustersecretstores; do
  kubectl get "${kind}.external-secrets.io" --all-namespaces \
    -o jsonpath='{range .items[*]}{.metadata.namespace}{"/"}{.metadata.name}{"\n"}{end}' |
    while IFS=/ read -r namespace name; do
      kubectl patch "${kind}.external-secrets.io" "$name" -n "$namespace" --type=merge -p '{}'
    done
done
```

* The spec does not change, so `metadata.generation` stays the same. The controller still reconciles each object once.
* If the command prints an error, fix the cause and run it again before you continue. An object that was not patched may still be stored as `v1beta1`.
* `-n` is empty for the cluster scoped kinds, and `kubectl` ignores it for them.
* Do not use `kubectl replace` for this. It can write `metadata.resourceVersion` into the `kubectl.kubernetes.io/last-applied-configuration` annotation, and the next `kubectl apply` of that object then fails with `metadata.resourceVersion: Invalid value: 0: must be specified for an update`.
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

**Using Go's default minimum is not itself a new behavior.** The breaking change is rejecting explicit TLS 1.0/1.1 minimums.

### Which connections are affected?

- The webhook HTTPS listener, which always uses TLS.
- The controller, webhook, and certcontroller metrics listeners when `--metrics-secure=true`.

These changes do **not** enable HTTPS for metrics automatically. There are no CRD or stored Secret migrations associated with this TLS cleanup, only a deployer configuration change.

### Minimum TLS version

| Configuration | ESO 3.0 behavior | Required action |
| --- | --- | --- |
| Minimum omitted or empty | Uses Go's default minimum, currently TLS 1.2. | None. |
| Explicit `1.2` or `1.3` | Remains supported as a user override. | Keep it if your security policy requires an explicit minimum; otherwise remove it to follow Go defaults. |
| Explicit `1.0` or `1.1` | Every component fails startup, including those serving metrics over plain HTTP. | Remove the override or replace it with `1.2` or `1.3`. Upgrade clients that cannot use TLS 1.2 or newer. |

An unset minimum does not force TLS 1.3: Go can negotiate TLS 1.2 or TLS 1.3 with a compatible client. Future ESO builds can inherit changes to Go's defaults. There is no legacy TLS compatibility flag.

### Helm installations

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

The chart refuses `1.0` and `1.1` in these three values when it renders the component that uses them, so `helm upgrade` stops before anything is applied. A disabled webhook or certificate controller does not check its value, so enabling it later can make `helm upgrade` fail.
It does not inspect `extraArgs`: a legacy value passed there stops the component at startup instead.

### Manifests and CLI installations

Remove `--tls-min-version=1.0` and `--tls-min-version=1.1` from container arguments. Either omit the flag to use Go defaults or explicitly select `--tls-min-version=1.2` or `--tls-min-version=1.3`.

Before selecting TLS 1.3 only, verify that every connecting client supports it, including the Kubernetes API server for webhook requests and monitoring clients for HTTPS metrics.

### Cipher suites

Custom cipher lists need no change. Go's insecure cipher suites remain unsupported. If a cipher name is rejected, choose from [`tls.CipherSuites()`](https://pkg.go.dev/crypto/tls#CipherSuites) or use Go defaults.

### Curve preferences and Go integrations

Existing curve names, P-curve aliases, and supported decimal CurveIDs remain accepted. Blank entries are ignored. You do not need to rewrite these settings for the centralization. An unset `--tls-curve-preferences` uses Go's default key exchanges; Go determines preference order even when a list is supplied.

For Go integrations, the exported `runtime/esutils.ParseCurvePreferences` helper has been removed. Command-line TLS parsing now lives inside the controller command. Integrations that imported that helper must configure their own `tls.Config.CurvePreferences`, using `crypto/tls` constants where possible.

### Provider client TLS defaults

Provider clients no longer explicitly set `MinVersion: tls.VersionTLS12` where it duplicates Go's or the SDK's default. With the current Go toolchain, the default minimum remains TLS 1.2, so this cleanup requires no provider configuration changes. Future builds can inherit stricter defaults rather than retaining a hardcoded TLS 1.2 minimum.

Custom CA bundles, client certificates, certificate-verification options, proxies, and HTTP/2 settings are preserved. Empty TLS configuration objects are retained where removing them could change HTTP/2 negotiation. Explicit stricter requirements, such as Cloud.ru's TLS 1.3 minimum, are unchanged.

The serving TLS flags described above do not configure outbound provider clients. OIDC token-exchange code and the shared HTTP transport helper are unchanged by this provider cleanup.

### Upgrade checklist

1. Inspect rendered arguments for all three deployments, not just the global Helm values.
2. Remove or replace TLS 1.0/1.1 minimums before upgrading.
3. Confirm that webhook and HTTPS metrics clients support the resulting TLS settings.
4. After rollout, check startup logs, webhook admission requests, and HTTPS metrics scrapes. Invalid TLS settings can prevent an affected component from starting.

See the [serving TLS policy](../api/controller-options.md#serving-tls-policy) for the supported configuration.

## ClusterExternalSecret finalizers changes

Since v0.20.0 the controller set two finalizers:

| Finalizer | Set on |
|-----------|--------|
| `externalsecrets.external-secrets.io/ces-<name>` | Every namespace selected by the `ClusterExternalSecret` called `<name>`. A long name is shortened. |
| `externalsecrets.external-secrets.io/clusterexternalsecret-cleanup` | Every `ClusterExternalSecret`. |

Release 3.0 no longer sets them. The namespace finalizer did not prevent the error it was added for, and a namespace that carried it stayed in `Terminating` whenever the controller was not there to remove it. See [#7368](https://github.com/external-secrets/external-secrets/issues/7368).

### What changes

* Deleting a `ClusterExternalSecret` no longer waits for the controller. Kubernetes garbage collection deletes its `ExternalSecret`s through their owner reference. A delete that fails is retried and logged by `kube-controller-manager`, not by External Secrets Operator.
* `kubectl delete clusterexternalsecret <name> --cascade=orphan` keeps every `ExternalSecret`. Before 3.0 the controller deleted some of them.
* Deleting a namespace only waits for the ExternalSecret finalizers, not the ClusterExternalSecret's finalizers. Other finalizers from other sources still apply.
* The controller finds the `ExternalSecret`s to delete by their owner reference, no longer by `status.provisionedNamespaces`. When a namespace is not selected anymore, or when `externalSecretName` changes, every `ExternalSecret` that the `ClusterExternalSecret` owns and no longer wants is deleted, including the ones its status did not list.
* A failed deletion of an outdated `ExternalSecret` is reported in `status.failedNamespaces` and retried with error backoff, independently of `refreshTime` (including `0`). Creation and updates for that CES are skipped in affected namespaces until deletion is accepted or the obsolete child is already absent; other namespaces and CES objects still reconcile. This does not wait for finalizers or garbage collection to finish.
* A namespace deleted while the controller creates an `ExternalSecret` or its target in it is no longer reported as a failure: no error is logged, the namespace is not added to `status.failedNamespaces`, and the `ExternalSecret` is not set to `Ready=False`.

### Cleanup finalizers explained

Since v0.20.0 the controller set two finalizers:

| Finalizer | Set on |
|-----------|--------|
| `externalsecrets.external-secrets.io/ces-<name>` | Every namespace selected by the `ClusterExternalSecret` called `<name>`. A long name is shortened. |
| `externalsecrets.external-secrets.io/clusterexternalsecret-cleanup` | Every `ClusterExternalSecret`. |

The namespace finalizer did not prevent the error it was added for, and a namespace that carried it stayed in `Terminating` whenever the controller was not there to remove it. See [#7368](https://github.com/external-secrets/external-secrets/issues/7368).

Releases 3.X no longer set these finalizers.

!!! warning "If you write the RBAC of the controller yourself"
    Grant `patch` on namespaces until 4.0 if you also run `ClusterExternalSecrets` to allow the removal of such finalizers.
    Without `patch`, the removal of a finalizer from a namespace fails, and is logged and retried.

For the 3.X releases, if `processClusterExternalSecret` is `true` (the default):

* the chart grants `patch` on namespaces.
* ESO removes the finalizers on namespaces (whether the `ClusterExternalSecret` that set them still exists or not) that were set before 3.0 release. When doing so, it logs the removal with the name of the namespace processed.
* ESO removes the finalizer on `ClusterExternalSecrets` that were set before 3.0 release. When doing so, it logs the removal with the name of `ClusterExternalSecret` processed.
* ESO processes `ClusterExternalSecrets`.

With `processClusterExternalSecret: false` or `scopedRBAC: true`, the processing of `ClusterExternalSecret` is off. No finalizer is removed (that includes namespace finalizers) automatically.
In this case, check if there are remnants on any of your `ClusterExternalSecrets` or `namespaces`.

```bash
kubectl get namespaces -o custom-columns=NAME:.metadata.name,FINALIZERS:.metadata.finalizers \
  | grep 'externalsecrets.external-secrets.io/ces-'
kubectl get clusterexternalsecrets -o custom-columns=NAME:.metadata.name,FINALIZERS:.metadata.finalizers \
  | grep 'externalsecrets.external-secrets.io/clusterexternalsecret-cleanup'
```

No output means that nothing is left, work is done.

If there are some, remove them by hand:

!!! note
    This shows the finalizers, then use the zero-based index of the one to remove in both `path` values below (the examples assume index `0`).
    The `test` operation makes the patch fail when that index holds another finalizer.
    Replace 0 with the index for the ESO finalizer if ESO does not have its finalizer in index 0 in the following commands.

```bash
# Removing ESO's finalizer on a namespace
kubectl get namespace <namespace> -o jsonpath='{.metadata.finalizers}'
kubectl patch namespace <namespace> --type=json \
  -p='[{"op":"test","path":"/metadata/finalizers/0","value":"externalsecrets.external-secrets.io/ces-<name>"},{"op":"remove","path":"/metadata/finalizers/0"}]'
# Removing ESO's finalizer on a ClusterExternalSecret
kubectl get clusterexternalsecret <name> -o jsonpath='{.metadata.finalizers}'
kubectl patch clusterexternalsecret <name> --type=json \
  -p='[{"op":"test","path":"/metadata/finalizers/0","value":"externalsecrets.external-secrets.io/clusterexternalsecret-cleanup"},{"op":"remove","path":"/metadata/finalizers/0"}]'
```

## RBAC changes for your users

`SecretStore` or a generator can make the controller connect to an endpoint and authenticate with a credential, both chosen by its author.
With some providers that credential is the identity of the controller itself. Writing them is (and always has been) an administrative permission, see the [threat model](threat-model.md#c02-least-privilege-rbac).

The chart creates roles for the users of External Secrets Operator, and aggregates them to the Kubernetes `view`, `edit` and `admin` ClusterRoles. Release 3.0 splits the role for writes in two.
The role names below start with the full name of your release, `external-secrets` by default.

| Role | Write access in 2.x | Write access in 3.0 |
|------|---------------------|---------------------|
| `external-secrets-edit`, aggregated to `edit` and `admin` | `ExternalSecret`, `PushSecret`, `SecretStore`, `ClusterSecretStore`, `ClusterPushSecret`, the generators, `ClusterGenerator`, `GeneratorState` | `ExternalSecret`, `PushSecret` |
| `external-secrets-platform-admin`, new, not aggregated, bound to nobody | | `SecretStore`, `ClusterSecretStore`, `ClusterExternalSecret`, `ClusterPushSecret`, the generators, `ClusterGenerator`, and `patch` and `delete` on `GeneratorState` |

Read access does not change: `external-secrets-view` is still aggregated to `view`, `edit` and `admin`.

### What happens when you upgrade

* Existing objects are not deleted or changed. The controller has its own role and keeps reconciling them.
* `cluster-admin` is not affected.
* Every other user, pipeline or controller that got its access through `edit`, `admin` or a binding to `external-secrets-edit` is denied when it creates, changes or deletes one of the resources that moved:

    ```
    Error from server (Forbidden): error when creating "store.yaml": secretstores.external-secrets.io is forbidden: User "jane" cannot create resource "secretstores" in API group "external-secrets.io" in the namespace "team-a"
    ```

* Deletes are denied too. A user can no longer uninstall a Helm release that contains a `SecretStore` or a generator, nor let a GitOps tool prune one. Depending on the tool, one denied object fails the whole sync.
* A namespace admin can no longer delete a `GeneratorState` or remove its finalizer. No role of the chart lets a user create one anymore. See [GeneratorState is an admin resource](security-best-practices.md#generatorstate-is-an-admin-resource).
* The access through `edit` and `admin` is only removed once every release in the cluster runs 3.0. Kubernetes adds up the rules of all the ClusterRoles aggregated to them: a second release that still runs 2.x keeps granting everything.
* Whoever installs the chart must hold the permissions of the roles it creates. `external-secrets-platform-admin` adds `create`, `delete` and `deletecollection` on `clusterexternalsecrets` to them. An installer that is not `cluster-admin` and lacks them fails with:

    ```
    clusterroles.rbac.authorization.k8s.io "external-secrets-platform-admin" is forbidden: user "deployer" (groups=["system:authenticated"]) is attempting to grant RBAC permissions not currently held:
    {APIGroups:["external-secrets.io"], Resources:["clusterexternalsecrets"], Verbs:["create" "delete" "deletecollection"]}
    ```

### Find out who is affected

Do this on your current 2.x release. List the bindings to the roles that lose access:

```bash
# The full name of your release. A release named "eso" gives "eso-external-secrets".
FULLNAME=external-secrets
kubectl get rolebindings,clusterrolebindings --all-namespaces -o json \
  | jq -r --arg edit "$FULLNAME-edit" '.items[] | select(.roleRef.name | IN("edit", "admin", $edit))
      | "\(.kind) \(.metadata.namespace // "-")/\(.metadata.name) -> \(.roleRef.name): \([.subjects[]? | [.kind, .namespace, .name | values] | join("/")] | join(", "))"'
```

A ServiceAccount is printed with its own namespace, like `ServiceAccount/ci-system/ci`. It can differ from the namespace of the binding.

The command does not know the ClusterRoles that you created yourself. If one of them aggregates the same roles as `edit` or `admin`, add its name to the list: its subjects are affected too.

A subject listed there is only affected if it writes one of the resources that moved. Your GitOps repositories and your audit logs tell you which ones do. To list what a subject is allowed to do on the resources of External Secrets Operator:

```bash
kubectl auth can-i --list -n <namespace> --as=<user> --as-group=<group> | grep -E 'external-secrets\.io|^[^ ]*\*'
kubectl auth can-i --list -n <namespace> --as=system:serviceaccount:<sa-namespace>:<sa-name> | grep -E 'external-secrets\.io|^[^ ]*\*'
```

`--as` does not carry the groups of a user: add one `--as-group` for each of their groups.
A line with a `*` in its resource, like `*.*`, does not come from the chart: that subject has a role with wildcards, and keeps the access it gives.

### Grant access again

Create your own roles and bindings before the upgrade: they work on 2.x and on 3.0. `external-secrets-platform-admin` only exists once 3.0 is installed.

* **Subjects that only write `ExternalSecret` and `PushSecret`**: nothing to do.
* **Platform administrators that are not `cluster-admin`**: bind them to `external-secrets-platform-admin` and to `external-secrets-edit` (to manage the ExternalSecrets/PushSecrets) after the upgrade.
* **Users that wrote their own `SecretStore`**: create it for them, with a credential that only reaches their own secrets. Do not replace it with a shared `ClusterSecretStore` without `conditions`! If misconfigured, multiple namespaces could read what its credential can read!
* **Users that wrote their own generators**: create the generators for them. One [`ClusterGenerator`](../api/generator/cluster.md) serves every namespace, and cannot be limited to some of them. Use it for the kinds that hold no credential, like `Password`, `UUID` and `SSHKey`.
  If only one namespace may use a generator, create the namespaced kind in that namespace. The users reference either one from their `ExternalSecret`.

!!! danger "Do not bind `external-secrets-platform-admin` to low privileged users"
    It includes `SecretStore`, the `Webhook` generator and `GeneratorState`. Each of them makes the controller connect to an endpoint that its author chooses, and some providers authenticate with the identity of the controller.
    Make sure to read the [threat model](threat-model.md#controls) if you do.

    A label can also grant this role, without any binding. The chart sets `commonLabels` on every role it creates, this one included.
    Do not put a label there that aggregates roles to another ClusterRole, like `rbac.authorization.k8s.io/aggregate-to-edit`: every subject bound to that ClusterRole would get the rules of `external-secrets-platform-admin`.

### Scoped installs

With `scopedRBAC: true` the chart creates Roles in the scoped namespace instead of ClusterRoles. Kubernetes only aggregates ClusterRoles, so these Roles were never part of `edit` and `admin`, in 2.x as in 3.0.

### Check after you upgrade

List again what a user of a namespace is allowed to do:

```bash
kubectl auth can-i --list -n <namespace> --as=<user> --as-group=<group> | grep -E 'external-secrets\.io|^[^ ]*\*'
```

Apart from the lines with a `*`, only `externalsecrets` and `pushsecrets` may show more than `get`, `list` and `watch`.
If another resource does, you will need to find the role and the bindings.

Analyse the combination for your environment (based on previous helm chart value configurations).

For example, if you want to audit the access to `SecretStores`, you might want to start by listing the `ClusterRoles` that grant it:

```bash
kubectl get clusterroles -o json \
  | jq -r '.items[] | select(any(.rules[]?; (.resources // [] | index("secretstores")) and (.verbs - ["get", "list", "watch"] | length > 0))) | .metadata.name'
```

`external-secrets-controller` and `external-secrets-platform-admin` are expected in that list. `edit` or `admin` is listed when another ClusterRole is still aggregated to it. Such ClusterRole will be listed too.

These might come from another release of the chart that still runs 2.x, or a role that does not come from the chart.
If only these two are listed, a binding gives one of them to this user, or a Role of the namespace grants the access.
