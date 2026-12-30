# Targeting Custom Resources

!!! warning "Maturity"
    At the time of this writing (1.11.2025) this feature is in heavy alpha status. Please consider the following documentation with the limitations and guardrails
    described below.

External Secrets Operator can create and manage resources beyond Kubernetes Secrets. When you need to populate ConfigMaps or Custom Resource Definitions with secret data from your external provider, you can use the manifest target feature.

!!! warning "Security Consideration"
    Custom resources are not encrypted at rest by Kubernetes. Only use this feature when you need to populate resources that do not contain sensitive credentials, or when the target resource is encrypted by other means.

This feature must be explicitly enabled in your deployment using the `--unsafe-allow-generic-targets` flag.

!!! warning "Not for Secrets"
    `spec.target.manifest` cannot name the core `v1` `Secret` kind; both the admission webhook
    and the controller reject it. To sync into a Secret, leave `spec.target.manifest` unset and
    use the default Secret target, which applies the Secret-specific validations this path does
    not. A `Secret` kind in a custom API group is a different resource and remains supported.
    This is a breaking change: see
    [Ownership and Deletion Policy](ownership-deletion-policy.md) for the migration.

!!! note "Namespaced Resources Only"
    With this feature you can only target namespaced resources - and resources can only be managed by an ExternalSecret in the same namespace as the resource. Templates cannot change the resource's namespace, name, `apiVersion` or `kind`: the namespace is the ExternalSecret's, the name is `spec.target.name` (or the ExternalSecret's name when omitted), and `apiVersion` and `kind` are the ones in `spec.target.manifest`. A template that sets any of them is ignored, not rejected; [Validations](ownership-deletion-policy.md#validations) lists which attempts are reported.

!!! note "Performance"
    Using generic targets or custom resources at the moment of this writing is ~20% slower than handling secrets due to certain missing features yet to be implemented.
    We recommend not overusing this feature without too many objects until further performance improvement are implemented.

## Basic ConfigMap Example

The simplest use case is creating a ConfigMap from external secrets. This is useful when applications expect configuration in ConfigMaps rather than Secrets, or when the data is not sensitive.

```yaml
{% include 'manifest-basic-configmap.yaml' %}
```

This creates a ConfigMap named `app-config` with the data populated from your secret provider.

## Custom Resource Definitions

You can target any custom resource that exists in your cluster. This example creates an Argo CD Application resource:

```yaml
{% include 'manifest-argocd-app.yaml' %}
```

The operator will create or update the Application resource with the data from your external secret provider.

## Templating with Custom Resources

Templates work with custom resources just as they do with Secrets. You can use the `template.data` field to create structured configuration:

```yaml
{% include 'manifest-templated-configmap.yaml' %}
```

## Advanced Path Targeting

When working with custom resources that have complex structures, you can use `target` to specify where template output should be placed. This is particularly useful for resources with nested specifications.

```yaml
{% include 'manifest-advanced-path.yaml' %}
```

The `target` field accepts dot-notation paths like `spec.database` or `spec.logging` to place the rendered template output at specific locations in the resource structure. When `target` is not specified it defaults to `Data` for backward compatibility with Secrets.

ESO renders every template once, then places what each template wrote:

- A `literal` writes a YAML map. ESO merges its entries into the map that `target` holds. When `target` is a path of one segment, such as `spec`, the map replaces the field.
- An item of a ConfigMap or a Secret goes under its own key at `target`. With `templateAs: KeysAndValues` it writes a YAML map, as a `literal` does.
- `Labels` and `metadata.labels` name the same field, and so do `Annotations` and `metadata.annotations`. Their values are text: a number becomes `"1"`.
- Template syntax in the output of a template stays text. ESO does not render it a second time.

A later template overwrites an earlier one on the same key. A value that its target cannot hold, for example a path through a field that holds text, fails the ExternalSecret with `the target cannot hold a rendered value` and the place of the template in the spec.

### Array Index Notation

Paths can navigate into arrays using `[n]` index notation, for example:

```yaml
target: spec.rules[0].from[0].source.notRemoteIpBlocks
```

This templates a resource like an Istio `AuthorizationPolicy`:

```yaml
spec:
  rules:
    - from:
        - source:
            notRemoteIpBlocks:
              - 10.0.0.0/8
```

Intermediate maps and arrays are created if they don't exist yet, and existing sibling keys in the same array element are preserved. Paths must start with a key; a bare leading index like `[0].foo` is rejected.

!!! note "Using `property` when templating `data`"
    The return of `data:` isn't an object on the template scope. If templated as a `string` it will fail in finding the right key. Therefore, something like this:
    ```yaml
      data:
        - secretKey: url
          remoteRef:
            key: slack-alerts/myalert-dev
    ```
    templated as a literal:
    ```yaml
    {% raw %}
    template:
      engineVersion: v2
      templateFrom:
        - literal: |
            api_url: {{ .url }}
          target: spec.slack
    {% endraw %}
    ```
    will not work. A property like `property: url` MUST be defined.

## Drift Detection

The operator detects manual changes to a target ConfigMap or custom resource using an informer for that resource's GVK. Whether it corrects the change immediately or waits for a refresh depends on `spec.target.creationPolicy`; see the [behavior matrix](ownership-deletion-policy.md#behavior-matrix).

## Metadata and Labels

You can add labels and annotations to your target resources using the template metadata:

```yaml
{% include 'manifest-labeled-configmap.yaml' %}
```

The operator automatically adds labels to track which resources it manages (See also [behavior matrix](ownership-deletion-policy.md))

## RBAC Requirements

When using custom resource targets, ensure the External Secrets Operator has appropriate RBAC permissions to create and manage those resources. The Helm chart provides configuration options to enable these permissions:

```yaml
genericTargets:
  enabled: true
  resources:
  - apiGroups: ["config.example.com"]
    resources: ["appconfigs"]
    verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
```

Without these permissions, the operator will not be able to create or update your target resources.
