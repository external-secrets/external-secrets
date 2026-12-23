# API Design for Out-of-Process Providers

## Problem Description

How should `ExternalSecret` and `PushSecret` resources reference out-of-process providers?

How would the equivalent of `ClusterSecretStore` look like?

## Context

Out-of-process providers run in separate pods and communicate with ESO Core via gRPC. We need an API design that enables:

- Service discovery: ESO Core must locate the provider middleware's gRPC endpoint
- Provider-specific configuration: Each provider middleware needs its own configuration (credentials, endpoints, etc.)
- Cluster-scoped and namespace-scoped resources
- Common provider behaviors (authentication scope, conditions, status)

## Options

### Option 1: Provider Indirection Layer *(implemented by PoC 1, #5527; rejected)*

ExternalSecret references a `Provider` or `ClusterProvider` resource, which then references a provider-specific custom resource.

**Architecture:**
```
ExternalSecret
  ├─> secretStoreRef.kind: Provider
  └─> secretStoreRef.name: my-provider
        └─> Provider
              ├─> spec.address: grpc://provider-service:8080
              └─> spec.providerRef
                    ├─> kind: SecretsManager
                    └─> name: team-blue-eu-west-2
```

![Out of Process Providers](./out-of-process-api-provider.png)

**Example:**
```yaml

apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: database-credentials
  namespace: external-secrets-system
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: Provider
    name: aws-provider
```

**Pros:**
- Common fields and behaviors are defined once on `Provider`/`ClusterProvider`
- Service discovery is explicit via `spec.address`
- No need for cluster-scoped variants of provider-specific CRDs
- Clear separation: `Provider` handles connectivity, provider-specific CR handles configuration

**Cons:**
- Additional layer of indirection increases complexity
- Users must understand two resource types instead of one
- Naming and responsibilities may be unclear to new users
- More verbose configuration
- *(updated)* `Provider` duplicates what `SecretStore` already is (the thing an `ExternalSecret` points at). Every `ExternalSecret` has to change `secretStoreRef.kind`, and features that live on stores today (`conditions`, `controller`, `retrySettings`, `refreshInterval`, flood gate, PushSecret finalizers) must be re-implemented on `Provider`. This is why #5527 was closed in favour of #6245.

### Option 2: Direct Reference *(rejected)*

ExternalSecret directly references provider-specific custom resources.

**Architecture:**
```
ExternalSecret
  ├─> secretStoreRef.apiVersion: aws.provider.external-secrets.io/v2alpha1
  ├─> secretStoreRef.kind: SecretsManager
  └─> secretStoreRef.name: team-blue-eu-west-2
```

![Out of Process Providers](./out-of-process-api-direct-ref.png)

**Example:**

```yaml

apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: database-credentials
  namespace: external-secrets-system
spec:
  refreshInterval: 1h
  secretStoreRef:
    apiVersion: aws.provider.external-secrets.io/v2alpha1
    kind: SecretsManager
    name: team-blue-eu-west-2

```

**Pros:**
- Simpler mental model: one reference instead of two
- Fewer resources to manage
- More intuitive for users familiar with Kubernetes patterns
- Cleaner YAML configuration

**Cons:**
- Each provider must implement cluster-scoped variants (e.g., `ClusterSecretsManager`, `ClusterParameterStore`)
- Significant boilerplate code for cluster-scoped resources
- Service discovery requires convention-based approach (e.g., labels on Service objects)
- Common fields must be duplicated across all provider CRDs
- No single place to configure authentication scope or shared behaviors
- ESO Core cannot interpret provider-specific fields

### *(new)* Option 3: Store-centric runtime split *(implemented by PoC 2/3, #6245 and #6710; adopted)*

`SecretStore` and `ClusterSecretStore` stay the objects that `ExternalSecret` and `PushSecret` reference. The store gains two optional references: *where* the provider middleware runs (`runtimeRef`, a core-owned transport object) and *what* configuration it uses (`providerConfig`, a provider-owned CRD). The inline `spec.provider` union remains for in-process providers and is mutually exclusive with the new references.

**Architecture:**
```
ExternalSecret / PushSecret                      (unchanged)
  └─> secretStoreRef: {kind: SecretStore, name: aws-prod}
        └─> SecretStore aws-prod
              ├─> spec.runtimeRef  ──> RuntimeConfig | ClusterRuntimeConfig   (core-owned: endpoint, protocol, tls, auth, timeout)
              └─> spec.providerConfig ──> <provider group>/<Kind> aws-prod       (provider-owned: region, auth, ...)
```

**Example:**
```yaml
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: aws-prod
  namespace: team-a
spec:
  runtimeRef:
    name: aws                      # RuntimeConfig in team-a (kind defaults to the store's scope)
  providerConfig:
    gvkRef:
      apiVersion: provider.external-secrets.io/v1alpha1
      kind: SecretsManager
      name: aws-prod
```

**Pros:**
- `ExternalSecret` and `PushSecret` manifests do not change at all. Migration is an edit to the store.
- Everything that already lives on stores keeps working for out-of-process providers: `conditions`, `controller`, `refreshInterval`, `retrySettings`, flood gate, PushSecret finalizers, the `status.capabilities` projection.
- One transport object per provider *deployment*, owned by the platform team; one configuration object per *store*, owned by the store author. Store authors touch two objects, the same count as today's "store + credentials Secret".
- `ClusterRuntimeConfig` is the shared provider middleware, owned by the platform team. A namespaced `RuntimeConfig` covers ESO installs scoped to a single namespace. Both are privileged; store authors only reference them.
- The provider-owned CRD is a real schema; the core never interprets its content.
- It is the Gateway API pattern (`GatewayClass` → `Gateway` → route), so it is recognisable.

**Cons:**
- Three kinds are involved (store, runtime config, provider CR) instead of one.
- The core keeps the `spec.provider` union for as long as `v1` stores are served (see Migration).
- `runtimeRef` is a field users might wish were implied (perhaps can be solved with a `defaultRuntimeRef` on Provider or a new CRD that matches providerGVKs with runtimeRefs - I don't really like this because it's even more CRs).

## Service Discovery

### Option 1: Explicit Address
The `Provider` resource contains `spec.address` pointing to the gRPC endpoint.

### Option 2: Convention-Based Discovery
ESO Core discovers services by:
- Label selectors on Service objects
- Naming conventions (e.g., `<provider-kind>-<name>`)
- Namespace discovery rules

### *(new)* Option 3: The runtime object is the registration *(adopted)*

`RuntimeConfig.spec.endpoint` (a TCP address, or a Unix socket for IPC) is the dial target (Option 1), and the existence of a `RuntimeConfig` is what makes a provider middleware known to ESO: the runtime config controller health-checks it, asks it what it serves (`Describe` RPC) and names the audience of the tokens the core sends to it. There is no label on the Service and no flag list on the controller. Label-based discovery (the 2025 recommendation for the previous certificate design) conflated "please manage certificates for this Service" with "this provider middleware may be used by store X"; the runtime config object expresses both, and RBAC on the runtime config object decides who may register a runtime.

## Trade-offs

| Aspect            | Option 1: Indirection     | Option 2: Direct Reference          | *(new)* Option 3: Store-centric split |
| ----------------- | ------------------------- | ----------------------------------- | ------------------------------------- |
| User Experience   | More complex              | Simpler                             | Unchanged for ES/PS authors; store authors edit the store |
| Implementation    | Less boilerplate          | More boilerplate                    | One dispatch branch in the client manager; two small CRDs |
| Extensibility     | Centralized common fields | Duplicated fields                   | Common fields stay on the store, where they already are |
| Service Discovery | Explicit                  | Convention-based                    | Explicit, on an RBAC-gated object |
| Maintenance       | Single controller pattern | Multiple cluster-scoped controllers | Existing store controllers plus one runtime config controller |
| Migration         | Rewrite every ES/PS       | Rewrite every ES/PS                 | Edit stores only; `esoctl migrate store` |

## API specification

The specification is written as annotated YAML. Comments state, per field, whether it is required, what the default is and who applies it (CRD default or controller at reconcile), the allowed values, and whether a rule is enforced by CEL or by the controller.

### `SecretStore` / `ClusterSecretStore` (`external-secrets.io/v1`)

Annotated reference; everything not shown is unchanged:

```yaml
# external-secrets.io/v1 SecretStore and ClusterSecretStore: fields added for
# out-of-process providers. Everything not shown here is unchanged.
#
# Reading guide for the comments:
#   required/optional  as the CRD schema enforces it
#   default            what applies when the field is omitted, and WHO applies it
#   CEL                a rule enforced by the API server (table below)
#   controller         a rule enforced at reconcile and reported in status.conditions
apiVersion: external-secrets.io/v1
kind: SecretStore                    # or ClusterSecretStore; differences are called out per field
metadata:
  name: aws-prod
  namespace: team-a                  # ClusterSecretStore: cluster-scoped, no namespace
spec:
  # ------------------------------------------------------------------ unchanged
  controller: ""                     # optional, unchanged
  refreshInterval: 1h                # optional, unchanged
  retrySettings: {}                  # optional, unchanged
  conditions: []                     # optional, ClusterSecretStore only, unchanged;
                                     # still gates which caller namespaces may use the store

  # ------------------------------------------------- in-process provider (existing)
  # provider: optional at the schema level (it used to be required).
  #   CEL: exactly one of spec.provider or spec.providerConfig must be set.
  #   CEL: spec.runtimeRef must be empty when spec.provider is set.
  #   Semantics unchanged: the provider middleware runs inside the controller.
  # provider:
  #   aws: {...}

  # ---------------------------------------------- out-of-process provider (new)
  # runtimeRef: WHERE the provider middleware process is.
  #   optional at the schema level; CEL: required when spec.providerConfig is set.
  runtimeRef:
    # kind: optional. Enum: RuntimeConfig | ClusterRuntimeConfig.
    #   default (applied by the controller at reconcile, not by a webhook):
    #     SecretStore        -> RuntimeConfig, resolved in metadata.namespace
    #     ClusterSecretStore -> ClusterRuntimeConfig
    #   CEL (ClusterSecretStore root): kind must not be RuntimeConfig.
    #   A SecretStore may reference a ClusterRuntimeConfig explicitly (shared provider middleware).
    kind: RuntimeConfig
    # name: required. DNS-1123 subdomain, 1..253 characters.
    #   controller: the runtime config must exist and be Ready, else Ready=False with
    #   reason RuntimeNotFound / RuntimeNotReady.
    name: aws

  # providerConfig: WHAT configuration the provider middleware loads. The core never reads the
  #   configuration itself; it forwards the reference over the wire.
  #   A union: exactly one member (MinProperties=1, MaxProperties=1). gvkRef is the
  #   only member in milestone 1. Other ways to name a configuration (keyRef, uuidRef,
  #   labelSelector, ...) can be added as new members without changing existing stores.
  providerConfig:
    # gvkRef: the configuration is an object named by apiVersion/kind/name, usually a
    #   provider-owned CRD. Any kind is valid, including v1 Secret or ConfigMap.
    gvkRef:
      # apiVersion: required. <group>/<version> of the provider-owned CRD.
      #   controller: must be in the runtime config's status.serves once populated,
      #   else Ready=False with reason ProviderConfigNotServed. Read from the runtime
      #   config's status; the store controller never calls Describe.
      apiVersion: provider.external-secrets.io/v1alpha1
      # kind: required.
      kind: SecretsManager
      # name: required. DNS-1123 subdomain, 1..253 characters.
      name: aws-prod
      # namespace: where the provider CR lives. It says nothing about credentials.
      #   SecretStore:        FORBIDDEN (CEL on the SecretStore root type); the CR is
      #                       always in metadata.namespace
      #   ClusterSecretStore: REQUIRED (CEL on the ClusterSecretStore root type);
      #                       typically an admin namespace holding ONE shared CR
      # namespace: external-secrets-system      # ClusterSecretStore only
      #
      # Credentials follow the references INSIDE the provider CR, not this field
      # (PROTOCOL.md P9); the core decides per call and sends credential_namespace:
      #   no namespace on a reference -> SecretStore: this store's namespace
      #                                  ClusterSecretStore: the CALLER's (ExternalSecret)
      #                                  namespace = referent authentication
      #   explicit namespace          -> honoured only through a ClusterSecretStore;
      #                                  REJECTED BY THE PROVIDER through a SecretStore
      #                                  unless it equals the CR's own namespace
      # so one CR serves every namespace the store's conditions admit.
      # providerConfig validation happens on the ESO controller (CEL + runtime); the
      # credential-reference rule is enforced by the provider middleware (it alone sees the CR).

status:
  # unchanged shape. New reason values on the Ready condition for providerConfig stores:
  #   ProviderRuntimeDisabled   controller flag --experimental-enable-provider-runtime is off
  #   RuntimeNotFound           runtimeRef does not resolve
  #   RuntimeNotReady           the runtime config is not Ready
  #   ProviderConfigNotServed   providerConfig.gvkRef kind not in RuntimeConfig.status.serves
  #   ProviderUnreachable       Validate RPC failed at transport level
  #   ProviderAuthenticationFailed  the provider middleware rejected the core's identity (Unauthenticated):
  #                             client certificate or ServiceAccount token not accepted
  #   ProviderValidationFailed  Validate RPC returned FAILED_PRECONDITION / PERMISSION_DENIED;
  #                             message carries the error code and request id
  #   DeferredValidation        Ready=True. A ClusterSecretStore whose provider CR has
  #                             credential references without a namespace (referent): what they
  #                             resolve to depends on the caller, so the provider middleware
  #                             answers UNKNOWN and the core defers. No flood gating; each
  #                             caller's credentials are checked when that caller uses the store.
  #                             v1 calls this ValidationUnknown
  capabilities: ReadWrite            # projected from the provider middleware's capability strings
  conditions:
  - type: Ready
    status: "True"
    reason: Valid                    # existing reason for a validated store
    message: "runtime ClusterRuntimeConfig/aws, provider SecretsManager/team-a/aws-prod"
```

CEL rules (all expressible in CRD schema; no webhook needed):

| Where | Rule | Message |
| --- | --- | --- |
| `SecretStoreSpec` | `(has(self.provider) && !has(self.providerConfig)) \|\| (!has(self.provider) && has(self.providerConfig))` | exactly one of `spec.provider` or `spec.providerConfig` must be set |
| `SecretStoreSpec` | `!(has(self.provider) && has(self.runtimeRef))` | `spec.runtimeRef` must be empty when `spec.provider` is set |
| `SecretStoreSpec` | `!has(self.providerConfig) \|\| has(self.runtimeRef)` | `spec.runtimeRef` is required when `spec.providerConfig` is set |
| `ProviderConfig` | `MinProperties=1`, `MaxProperties=1` (schema, not CEL) | exactly one member of `providerConfig` must be set |
| `SecretStore` root | `!has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| !has(self.spec.providerConfig.gvkRef.__namespace__)` | `spec.providerConfig.gvkRef.namespace` is not allowed on `SecretStore` |
| `ClusterSecretStore` root | `!has(self.spec.runtimeRef) \|\| !has(self.spec.runtimeRef.kind) \|\| self.spec.runtimeRef.kind != 'RuntimeConfig'` | `ClusterSecretStore` may only reference a `ClusterRuntimeConfig` |
| `ClusterSecretStore` root | `!has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| has(self.spec.providerConfig.gvkRef.__namespace__)` | `spec.providerConfig.gvkRef.namespace` is required on `ClusterSecretStore` |

Differences from #6710: `providerConfig.gvkRef.namespace` is forbidden on `SecretStore` instead of "must equal metadata.namespace" (CEL cannot read `metadata.namespace`; forbidding the field is both expressible and simpler); no mutating webhook defaulter for `runtimeRef.kind` (the controller applies the scope-matching default deterministically, see [VALIDATION.md](./VALIDATION.md) V8); no `AuthenticationScope` type.

### `RuntimeConfig` (namespaced) and `ClusterRuntimeConfig` (cluster) (`external-secrets.io/v1alpha1`) *(updated: composable transport)*

Both share the same spec and status. A runtime config describes how the core reaches **one provider middleware**. Its transport is composed from four independent axes:

| Axis | Field | Values | Default |
| --- | --- | --- | --- |
| Endpoint | `spec.endpoint` | `address` (TCP `host:port`) **or** `socket` (Unix domain socket path, IPC) | required, exactly one |
| Wire protocol | `spec.protocol` | `grpc` (protobuf over HTTP/2); `http` *(development only)*: the same services as JSON over HTTP, Connect-compatible | `grpc` |
| Transport security | `spec.tls` | `enabled` on or off; the server certificate comes from the `Managed` issuer (by default pod certificates from the ESO signer, [AUTHENTICATION.md](./AUTHENTICATION.md)) or an `External` one verified through `caBundle`/`caRef` | `{enabled: true, issuer: Managed}` for `address`; `{enabled: false}` for `socket` |
| Client authentication | `spec.auth` | `clientCertificate` (presented in the TLS handshake, which is what makes it mutual TLS), `serviceAccountToken` (a token whose audience names the runtime config); zero or more | `{clientCertificate: {}}` for `address` with TLS; none for `socket` |

Why composable rather than "mTLS or nothing": a large share of ESO users cannot run the ESO signer or any in-cluster PKI, and some of them bootstrap their PKI *with* ESO (ESO delivers the HMAC keys their internal CA needs to issue anything). A transport that requires certificates issued inside the cluster cannot be the only option for them, and a sidecar over a Unix socket needs none. Making the axes explicit also leaves room for later compositions without another API change.

Annotated reference for `RuntimeConfig`; the rules that differ for `ClusterRuntimeConfig` follow it:

```yaml
# external-secrets.io/v1alpha1 RuntimeConfig: how the ESO core reaches ONE provider middleware.
# ClusterRuntimeConfig has the same spec and status; the block after this one lists the
# fields whose rules differ.
#
# Reading guide for the comments:
#   required/optional  as the CRD schema enforces it
#   default            what applies when the field is omitted, and WHO applies it
#   CEL                a rule enforced by the API server (table under "Transport compositions")
#   controller         a rule enforced by the runtime config controller and reported in status
#   flag               only accepted when the controller runs with
#                      --experimental-allow-insecure-provider-transport
apiVersion: external-secrets.io/v1alpha1
kind: RuntimeConfig
metadata:
  name: aws
  namespace: team-a                  # namespaced: usable only by SecretStores in team-a
spec:
  # endpoint: required. CEL: exactly one of address or socket.
  endpoint:
    # address: TCP "host:port". No scheme, no path.
    #   With tls.issuer Managed it must be a Service DNS name
    #   <service>.<namespace>.svc[.<cluster-domain>]:<port>, and for a RuntimeConfig the
    #   Service namespace must equal metadata.namespace (controller; a RuntimeConfig serves
    #   the SecretStores of its own namespace, so with Managed it only dials provider
    #   middlewares there). Any other address needs tls.issuer External.
    address: provider-aws.team-a.svc:8443
    # socket: absolute path of a Unix domain socket reachable from the ESO controller pod
    #   (IPC composition: the provider middleware runs as a sidecar container, the socket lives on a
    #   volume shared with the controller). CEL: TLS off and no auth. Not flagged
    #   insecure: there is no network path.
    #   CEL (RuntimeConfig root): forbidden on a namespaced RuntimeConfig. A socket targets
    #   the controller pod itself and nothing authenticates its other end, so only a
    #   cluster administrator may create one, through a ClusterRuntimeConfig.
    # socket: /var/run/external-secrets/aws.sock

  # protocol: optional. Enum: grpc | http. default: grpc (CRD default).
  #   grpc  protobuf over HTTP/2, the contract in PROTOCOL.md
  #   http  development only; flag. The same services as JSON over HTTP
  #         (Connect-compatible), PROTOCOL_HTTP.md. controller: without the flag,
  #         Ready=False with reason ProtocolNotSupported
  protocol: grpc

  # protocolVersion: optional. Pins the contract version (PROTOCOL.md P5), e.g. v1alpha1.
  #   unset (default): the controller negotiates: newest version the core supports,
  #         then the previous one, and writes the result to status.protocolVersion.
  #   set:  no negotiation. The controller calls Describe on this version only and
  #         every call uses it. If the core does not support the version, or the
  #         runtime answers Unimplemented or does not list it, Ready=False with reason
  #         IncompatibleProtocol; the controller never falls back to another version.
  #   Pattern ^v[0-9]+((alpha|beta)[0-9]+)?$, not an enum, so that an older core does not
  #   reject the object; support is checked by the controller.
  # protocolVersion: v1alpha1

  # tls: optional. The transport. default (controller):
  #   endpoint.address -> {enabled: true, issuer: Managed}
  #   endpoint.socket  -> {enabled: false}
  tls:
    # enabled: optional. default: true for an address, false for a socket.
    #   CEL: a socket endpoint must not enable TLS.
    #   false on an address is cleartext: development only; flag.
    enabled: true
    # issuer: who issues the SERVER certificate, and therefore which CA ESO trusts.
    #   Enum: Managed | External. default: Managed.
    #   Managed   the core uses its pod's own certificate and trust bundle, mounted at
    #             install time: by default pod certificates from the ESO signer (AUTHENTICATION.md);
    #             caBundle, caRef and insecureSkipVerify are forbidden (CEL)
    #   External  the operator issues it (cert-manager, corporate PKI, a chart-generated
    #             self-signed certificate); exactly one of caBundle, caRef,
    #             insecureSkipVerify is required (CEL)
    issuer: Managed
    # caBundle: <base64 PEM bundle>          # server CA, inline
    # caRef:                                 # server CA, by reference
    #   kind: ConfigMap                      #   Enum: Secret | ConfigMap
    #   name: corp-root-ca
    #   namespace: ""                        #   RuntimeConfig: must be empty (CEL); ClusterRuntimeConfig: required (CEL)
    #   key: ca.crt                          #   default: ca.crt
    # insecureSkipVerify: false              # development only; flag
    # serverName: optional. SNI and hostname verification override.
    #   default: the host part of endpoint.address.
    # serverName: ""

  # auth: optional. How ESO proves ITSELF to the provider. Zero or more mechanisms.
    #   default (controller): {clientCertificate: {}} for an address with TLS; nothing for a socket.
  #   An explicit empty `auth: {}` suppresses that default: no mechanism at all.
  #   CEL: auth requires tls.enabled (nothing authenticates over cleartext).
  #   CEL: a socket endpoint has no auth (the container boundary is the identity).
    #   An address with TLS and `auth: {}` is HTTPS(dev): flag; Insecure=True.
  auth:
    # clientCertificate: presented in the TLS handshake; this is what makes the TLS mutual.
    #   {}         the core pod's own certificate from the Managed issuer
    #              (CEL: requires tls.issuer Managed). This is the default.
        #   secretRef  bring your own: a kubernetes.io/tls Secret with tls.crt and tls.key, as
    #              cert-manager writes it (optionally ca.crt)
    #              (CEL: required with tls.issuer External, forbidden with Managed).
    #              RuntimeConfig: secretRef.namespace must be empty (CEL);
    #              ClusterRuntimeConfig: required (CEL).
    clientCertificate: {}
    # serviceAccountToken: a short-lived ServiceAccount token of the ESO controller, minted per
    #   runtime config and sent as request metadata. The provider middleware verifies its
    #   issuer, subject, audience and expiry, offline or with TokenReview (AUTHENTICATION.md);
    #   its audience is what the provider middleware authorizes on (AUTHORIZATION.md). Needs no
    #   PKI on the client side. May be combined with clientCertificate; the provider chart
    #   renders both.
    # serviceAccountToken:
    #   audience: default <kind>/<namespace>/<name> of the runtime config, for example
    #     runtimeconfig/team-a/aws. CEL (RuntimeConfig root): only a ClusterRuntimeConfig
    #     may set it, so a tenant cannot make the core mint another runtime config's token.

  # timeout: optional. Per-call deadline for every RPC to this runtime. default: 30s.
  timeout: 30s

  # refreshInterval: optional. How often the controller reconciles this runtime config
  #   without a spec change: health check, then Describe, then status (serves,
  #   maintenance, protocolVersion). A spec change reconciles immediately, as today.
  #   A metav1.Duration ("5m", "1h"); 0 or unset uses the controller's
  #   --store-requeue-interval (default 5m), the same default as stores.
  refreshInterval: 5m

  # maxConnectionAge: optional. The core re-dials its connection to this provider middleware once
  #   the connection is older than this, so rotated certificates and credentials take
  #   effect even when nothing else changed. default: 1h. CEL: at least 1m.
  maxConnectionAge: 1h

status:
  observedGeneration: 3
  # transport: effective composition after defaults, also shown as a printer column.
  #   grpc+mtls | grpc+mtls+token | grpc+tls | grpc+tls+token | grpc+cleartext | grpc+ipc,
  #   and the same with http+ for protocol: http, development only (http+cleartext, ...)
  transport: grpc+mtls
  conditions:
  # Ready reasons: Healthy | Unreachable | TLSConfigFailed | IncompatibleProtocol |
  #   InsecureTransportNotAllowed | AuthMethodNotAllowed | ProtocolNotSupported |
  #   AuthenticationFailed | ContractViolation
  #   AuthenticationFailed  the provider middleware rejected the core's identity (Unauthenticated) on
  #                         health or Describe: client certificate or ServiceAccount token
  #                         not accepted
  #   ContractViolation     a response's Resolved self-report broke the credential-namespace
  #                         rule (PROTOCOL.md "Contract enforcement"); dispatch to this
  #                         runtime stops, and the controller reopens it one call at a time
  #                         with exponential backoff until a call reports a correct Resolved
  - type: Ready
    status: "True"
    reason: Healthy
  # Insecure is True whenever a development composition is in effect.
  #   reasons: Cleartext | NoClientAuthentication | ServerNotVerified
  - type: Insecure
    status: "False"
    reason: MutualTLS
  # Filled from Runtime.Describe (PROTOCOL.md).
  # protocolVersion: the version every call uses: spec.protocolVersion when pinned,
  #   the negotiated one otherwise.
  protocolVersion: v1alpha1
  # maintenance: the provider middleware's maintenance status from Describe: Maintained |
  #   NotMaintained | Deprecated; empty when the provider middleware makes no claim. NotMaintained
  #   and Deprecated also raise v1's StoreUnmaintained / StoreDeprecated Warning events
  #   on every store and generator that uses this runtime.
  maintenance: Maintained
  # serves: GVKs a store's or a generator's providerConfig may name (not necessarily
  #   CRDs). Stores, generators, ExternalSecrets and PushSecrets check it here, without
  #   calling the runtime. Which operations a configuration supports is not listed
  #   here: it comes from Capabilities, per configuration, onto the store's status.
  serves:
  - apiVersion: provider.external-secrets.io/v1alpha1
    kind: SecretsManager
  - apiVersion: provider.external-secrets.io/v1alpha1
    kind: ParameterStore
  - apiVersion: provider.external-secrets.io/v1alpha1
    kind: ECRAuthorizationToken
```

```yaml
# external-secrets.io/v1alpha1 ClusterRuntimeConfig: identical to RuntimeConfig (above)
# except for the rules below. It is a cluster-admin object:
# a SecretStore in any namespace and every ClusterSecretStore may reference it.
apiVersion: external-secrets.io/v1alpha1
kind: ClusterRuntimeConfig
metadata:
  name: aws                          # cluster-scoped, no namespace
spec:
  endpoint:
    # address: with tls.issuer Managed the Service may be in ANY namespace.
    address: provider-aws.external-secrets-system.svc:8443
  protocol: grpc
  tls:
    enabled: true
    issuer: External
    # caRef.namespace: REQUIRED on ClusterRuntimeConfig (CEL on the root type; no runtime config namespace to default to).
    caRef:
      kind: ConfigMap
      name: corp-root-ca
      namespace: security
      key: ca.crt
  auth:
    clientCertificate:
      # secretRef.namespace: REQUIRED on ClusterRuntimeConfig (CEL on the root type).
      secretRef:
        name: eso-provider-aws-client
        namespace: external-secrets-system
  timeout: 30s
# status: identical to RuntimeConfig.
```

Printer columns: `Transport`, `Ready`, `Age`. The `Insecure` condition is `True` whenever a development composition is in effect, so `kubectl get runtimeconfigs` shows it.

#### Transport compositions

The rows are named after the compositions this design set is asked to support. The core accepts exactly these; anything else is rejected by CEL or by the runtime config controller with the reason shown.

| Name | `endpoint` | `protocol` | `tls` | `auth` | Requires `--experimental-allow-insecure-provider-transport` | Intended for |
| --- | --- | --- | --- | --- | --- | --- |
| **gRPC+MTLS, managed** (default) | `address` | `grpc` | `enabled`, `issuer: Managed` | `clientCertificate: {}`, issued by the same issuer; optionally with `serviceAccountToken` | no | in-cluster production with no external PKI |
| **gRPC+MTLS, external PKI** | `address` | `grpc` | `enabled`, `issuer: External`, `caBundle` or `caRef` | `clientCertificate.secretRef` (cert-manager, corporate PKI); optionally with `serviceAccountToken` | no | clusters that already run a PKI |
| **gRPC+IPC** (`ClusterRuntimeConfig` only) | `socket` | `grpc` | `enabled: false` | none (the container boundary) | no | clusters that cannot run any PKI; providers shipped as sidecars |
| **HTTPS(dev)** | `address` | `grpc` or `http` | `enabled`, `issuer: External` with `caBundle`, `caRef` or `insecureSkipVerify` | `auth: {}` (explicit opt-out of the default) | **yes** | development; a TLS endpoint without client authentication is readable by any pod that can reach it |
| **HTTP(dev)** | `address` | `http` or `grpc` | `enabled: false` | none | **yes** | local development, kind clusters |
| **gRPC+TLS + ServiceAccount token** | `address` | `grpc` | `enabled`, `issuer: External`, `caBundle`/`caRef` (e.g. a chart-generated self-signed serving certificate) | `serviceAccountToken`, verified by the provider middleware | no | the production answer for clusters without a PKI that still want network isolation and per-provider identity |

Rules the table encodes:

- A `socket` endpoint has no network path: TLS is off and `auth` is absent (CEL), and the composition is not flagged insecure. Isolation is the container boundary, not the network.
- A `socket` endpoint is only accepted on a `ClusterRuntimeConfig` (CEL). The socket lives inside the ESO controller pod, and the core trusts whatever listens on it, so pointing the core at one is a cluster-administrator decision. Namespaced `RuntimeConfig`es are the exception for tenants who run their own provider middleware over the network, not a way into the controller pod (to be detailed on further documents).
- Any `address` composition **without an `auth` mechanism**, **without TLS** (`enabled: false`), or **without server verification** (`insecureSkipVerify`) is development-only: the runtime config controller sets `Ready=False/InsecureTransportNotAllowed` unless it runs with `--experimental-allow-insecure-provider-transport`, and sets `Insecure=True` when it does.
- An explicit empty `auth: {}` is the opt-out of the `clientCertificate` default and the only way to express HTTPS(dev); omitting `auth` means the default.
- `auth` needs an encrypted transport: no mechanism is accepted with `tls.enabled: false` (CEL).
- The `Managed` issuer issues the server certificate and, when `auth.clientCertificate` is present without `secretRef`, the client certificate too. A `Managed` client certificate with an `External` server certificate is rejected (CEL): the provider middleware would need ESO's trust bundle as its client CA next to another server CA, for the saving of one `Certificate` object.
- `Managed` requires an `address` that is a Service DNS name, and for a namespaced `RuntimeConfig` a Service in the runtime config's own namespace ([AUTHENTICATION.md](./AUTHENTICATION.md)).
- `protocol: http` is for development, to see the calls and send them with `curl`. It is slower than gRPC, so the runtime config controller sets `Ready=False/ProtocolNotSupported` unless it runs with `--experimental-allow-insecure-provider-transport`. With the flag, every row also works with `http`: only the message layer changes, and `tls` and `auth` work the same. `http` alone does not set `Insecure=True`, which reports missing TLS, server verification or client authentication.
- Controller flags bound which issuers and `auth` mechanisms runtime configs may use; anything else gives `Ready=False/AuthMethodNotAllowed` ([AUTHENTICATION.md](./AUTHENTICATION.md) "Controller flags").

CEL rules on the runtime config (content-only; the flag check is runtime):

| Rule | Message |
| --- | --- |
| `has(self.endpoint.address) != has(self.endpoint.socket)` | exactly one of `endpoint.address` or `endpoint.socket` must be set |
| `!has(self.endpoint.socket) \|\| !has(self.tls) \|\| !(has(self.tls.enabled) && self.tls.enabled)` | a socket endpoint does not use TLS |
| `!has(self.endpoint.socket) \|\| !has(self.auth) \|\| (!has(self.auth.clientCertificate) && !has(self.auth.serviceAccountToken))` | a socket endpoint has no client authentication |
| `!has(self.auth) \|\| (!has(self.auth.clientCertificate) && !has(self.auth.serviceAccountToken)) \|\| !has(self.tls) \|\| !has(self.tls.enabled) \|\| self.tls.enabled` | client authentication requires TLS |
| `!has(self.tls) \|\| [has(self.tls.caBundle), has(self.tls.caRef), has(self.tls.insecureSkipVerify) && self.tls.insecureSkipVerify].filter(x, x).size() <= 1` | at most one of `caBundle`, `caRef`, `insecureSkipVerify` |
| `!has(self.tls) \|\| !has(self.tls.issuer) \|\| self.tls.issuer != 'External' \|\| has(self.tls.caBundle) \|\| has(self.tls.caRef) \|\| (has(self.tls.insecureSkipVerify) && self.tls.insecureSkipVerify)` | the `External` issuer needs a way to verify the server |
| `!has(self.tls) \|\| (has(self.tls.issuer) && self.tls.issuer == 'External') \|\| (!has(self.tls.caBundle) && !has(self.tls.caRef) && !(has(self.tls.insecureSkipVerify) && self.tls.insecureSkipVerify))` | the `Managed` issuer provides the server CA itself |
| `!has(self.auth) \|\| !has(self.auth.clientCertificate) \|\| (has(self.auth.clientCertificate.secretRef) == (has(self.tls) && has(self.tls.issuer) && self.tls.issuer == 'External'))` | `clientCertificate.secretRef` is required with the `External` issuer and forbidden with `Managed` |
| `RuntimeConfig` root: `!has(self.spec.auth) \|\| !has(self.spec.auth.clientCertificate) \|\| !has(self.spec.auth.clientCertificate.secretRef) \|\| !has(self.spec.auth.clientCertificate.secretRef.__namespace__)` | `clientCertificate.secretRef.namespace` is not allowed on `RuntimeConfig` |
| `ClusterRuntimeConfig` root: `!has(self.spec.auth) \|\| !has(self.spec.auth.clientCertificate) \|\| !has(self.spec.auth.clientCertificate.secretRef) \|\| has(self.spec.auth.clientCertificate.secretRef.__namespace__)` | `clientCertificate.secretRef.namespace` is required on `ClusterRuntimeConfig` |
| `RuntimeConfig` root: `!has(self.spec.tls) \|\| !has(self.spec.tls.caRef) \|\| !has(self.spec.tls.caRef.__namespace__)` | `caRef.namespace` is not allowed on `RuntimeConfig` |
| `RuntimeConfig` root: `!has(self.spec.endpoint.socket)` | `endpoint.socket` is only allowed on `ClusterRuntimeConfig` |
| `ClusterRuntimeConfig` root: `!has(self.spec.tls) \|\| !has(self.spec.tls.caRef) \|\| has(self.spec.tls.caRef.__namespace__)` | `caRef.namespace` is required on `ClusterRuntimeConfig` |
| `!has(self.auth) \|\| !has(self.auth.serviceAccountToken) \|\| !has(self.tls) \|\| !has(self.tls.insecureSkipVerify) \|\| !self.tls.insecureSkipVerify` | a ServiceAccount token is never sent to an unverified server |
| `RuntimeConfig` root: `!has(self.spec.auth) \|\| !has(self.spec.auth.serviceAccountToken) \|\| !has(self.spec.auth.serviceAccountToken.audience)` | `serviceAccountToken.audience` is only allowed on `ClusterRuntimeConfig` |
| `ClusterRuntimeConfig` root: `!has(self.spec.auth) \|\| !has(self.spec.auth.serviceAccountToken) \|\| !has(self.spec.auth.serviceAccountToken.audience) \|\| !self.spec.auth.serviceAccountToken.audience.startsWith('runtimeconfig/')` | `serviceAccountToken.audience` must not take the `runtimeconfig/` form of a namespaced runtime config |

#### Examples

Default, managed mutual TLS (what the provider chart renders):

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: ClusterRuntimeConfig
metadata:
  name: aws
spec:
  endpoint:
    address: provider-aws.external-secrets-system.svc:8443
  # protocol: grpc, tls: {enabled: true, issuer: Managed} and auth: {clientCertificate: {}} are the defaults
  timeout: 30s
status:
  transport: grpc+mtls
  conditions:
  - type: Ready
    status: "True"
    reason: Healthy
  protocolVersion: v1alpha1
  maintenance: Maintained
  serves:
  - apiVersion: provider.external-secrets.io/v1alpha1
    kind: SecretsManager
  - apiVersion: provider.external-secrets.io/v1alpha1
    kind: ParameterStore
```

Mutual TLS with an existing PKI (cert-manager issued both certificates):

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: ClusterRuntimeConfig
metadata:
  name: vault
spec:
  endpoint:
    address: provider-vault.security.svc:8443
  tls:
    enabled: true
    issuer: External
    caRef:
      kind: ConfigMap
      name: corp-root-ca
      namespace: security
      key: ca.crt
    serverName: provider-vault.security.svc
  auth:
    clientCertificate:
      secretRef:
        name: eso-provider-vault-client
        namespace: external-secrets-system
```

IPC: the provider middleware runs as a sidecar container of the ESO controller and listens on a Unix socket on a shared volume:

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: ClusterRuntimeConfig
metadata:
  name: aws
spec:
  endpoint:
    socket: /var/run/external-secrets/aws.sock
  # tls defaults to {enabled: false} and auth to nothing for a socket; not an insecure composition
status:
  transport: grpc+ipc
```

```yaml
# ESO chart values rendering the sidecar and the shared volume
providerRuntime:
  enabled: true
  sidecars:
  - name: aws
    image: oci.external-secrets.io/external-secrets/provider-aws:v2.16.0
    socket: /var/run/external-secrets/aws.sock
```

HTTPS(dev): the provider middleware has a server certificate (here self-signed by its chart) but no client authentication:

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: RuntimeConfig
metadata:
  name: fake
  namespace: dev
spec:
  endpoint:
    address: provider-fake.dev.svc:8443
  tls:
    enabled: true
    issuer: External
    caRef:
      kind: Secret
      name: provider-fake-serving-cert
      key: ca.crt
    # or, for a throwaway environment: insecureSkipVerify: true
  auth: {}              # explicit empty auth opts out of the clientCertificate default: nothing authenticates ESO
status:
  transport: grpc+tls
  conditions:
  - type: Insecure
    status: "True"
    reason: NoClientAuthentication
  - type: Ready
    status: "True"    # only because the controller runs with --experimental-allow-insecure-provider-transport
```

HTTP(dev): plain JSON over HTTP on a kind cluster, without gRPC. Every call is a readable `POST` that can be logged, or sent by hand with `curl`, to check that a provider middleware works ([PROTOCOL_HTTP.md](./PROTOCOL_HTTP.md) "Developing without gRPC"):

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: RuntimeConfig
metadata:
  name: fake
  namespace: dev
spec:
  endpoint:
    address: provider-fake.dev.svc:8080
  protocol: http
  tls:
    enabled: false
status:
  transport: http+cleartext
  conditions:
  - type: Insecure
    status: "True"
    reason: Cleartext
```

ServiceAccount-token authentication over TLS without a client certificate, the no-PKI production composition. The provider chart generates a self-signed serving certificate and publishes its CA; ESO presents a short-lived token whose audience names the runtime config; the provider middleware verifies it and authorises the ESO controller's ServiceAccount. The audience is a plain string built from the runtime config's kind and name (and namespace, for a `RuntimeConfig`). The provider middleware compares it with the audiences in its own configuration and never reads the runtime config, so this works the same outside the cluster ([AUTHENTICATION.md](./AUTHENTICATION.md) "Verifying the token").

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: ClusterRuntimeConfig
metadata:
  name: aws
spec:
  endpoint:
    address: provider-aws.external-secrets-system.svc:8443
  tls:
    enabled: true
    issuer: External
    caRef:
      kind: ConfigMap
      name: provider-aws-serving-ca
      namespace: external-secrets-system
      key: ca.crt
  auth:
    serviceAccountToken: {}   # audience defaults to clusterruntimeconfig/aws
```


### Provider-owned configuration CRDs

Conventions for the object a `providerConfig.gvkRef` points at. The group may hold more than configuration kinds: a provider middleware that wants request-level authorization ships its own policy CRD next to its configuration CRD, and the core never reads either ([PROTOCOL.md](./PROTOCOL.md) P8). #6710 placed these types under `apis/provider/<name>/v2alpha1`, which ties their versioning to the core API module and forces the core to depend on them; they belong in the provider middleware's module.

```yaml
# Provider-owned configuration CRD: the object a SecretStore's providerConfig.gvkRef points at.
# The ESO core never reads it; the provider middleware loads it by the coordinates it receives.
#
# Conventions (not enforced by ESO, enforced by review for ESO-maintained providers):
#   group     provider.external-secrets.io for ESO-maintained providers; third parties use
#             their own group, the core does not care
#   version   owned by the provider middleware; v1alpha1 for every provider middleware at first
#   scope     Namespaced. No Cluster<Kind> variant exists: cluster-wide use goes through
#             ClusterSecretStore + providerConfig.gvkRef.namespace
#   spec      for providers that exist in v1, the spec IS the v1 provider spec
#             (esv1.FakeProvider, esv1.AWSProvider split by service, ...), so a v1 inline
#             spec.provider.<name> body converts to a provider CR by moving it under spec;
#             where v1 bundles several services behind a discriminator (AWS service:
#             SecretsManager|ParameterStore), the provider middleware exposes one kind per service
#   types     live in the provider middleware's own module (providers/v2/<name>/api/v1alpha1), not in
#             the apis module; the CRD YAML ships with the provider middleware's chart
#   status    optional; written only by the provider middleware's own controller if it has one
#   credentials  SecretKeySelector / ServiceAccountSelector fields are resolved by the provider middleware
#             in the namespace the core passes in RequestContext (PROTOCOL.md), never in a
#             namespace taken from the CR itself for a SecretStore
#   other kinds  a provider middleware may ship any further CRDs it needs (authorization policies, cache
#             settings, ...). ESO never reads them. Whether a given request may read a given
#             secret is the provider middleware's decision, taken on the RequestContext of the call
#             (PROTOCOL.md P8); the core enforces namespace boundaries only, and mTLS already
#             answers who is calling
apiVersion: provider.external-secrets.io/v1alpha1
kind: SecretsManager
metadata:
  name: aws-prod
  namespace: team-a                  # same namespace as the SecretStore that references it,
                                     # or providerConfig.gvkRef.namespace of the ClusterSecretStore that does
spec:                                # == esv1.AWSProvider minus the `service` discriminator
  region: eu-central-1
  role: arn:aws:iam::123456789012:role/eso-prod
  auth:
    jwt:
      serviceAccountRef:
        name: app-secrets            # no namespace: resolved where the core says (credential_namespace):
                                     # this CR's namespace for a SecretStore, the CALLER's namespace for a
                                     # ClusterSecretStore (referent authentication). An explicit namespace
                                     # here is honoured only through a ClusterSecretStore and is REJECTED
                                     # BY THE PROVIDER through a SecretStore unless it equals this CR's
                                     # namespace (v1 rule; the core cannot see inside this CR, so it
                                     # cannot pre-check it).
                                     # The provider middleware's RBAC can be limited to serviceaccounts/token for this
                                     # one ServiceAccount, which v1 cannot do (the core needs it everywhere)
  secretsManager:
    forceDeleteWithoutRecovery: false
# status: provider-defined, optional
```
Note this gives the benefit that this provider middleware above can be given permissions to `serivceaccount/tokens` only for `app-secrets` which is an improvement vs ESO as of today (users need to harden it themselves).

### Resolution and scope rules (what the core enforces at reconcile)

Two namespaces are involved and they are different things: where the provider CR *lives* (`providerConfig.gvkRef.namespace`, or the store namespace) and where credential references inside that CR *resolve* (`credential_namespace`, decided by the core per call and sent in `RequestContext`, [PROTOCOL.md](./PROTOCOL.md) P9).

| Store kind | `runtimeRef.kind` | Runtime config resolved where | `providerConfig.gvkRef.namespace` | Provider CR lives in | Namespace-less credential refs resolve in | Explicit namespace on a credential ref |
| --- | --- | --- | --- | --- | --- | --- |
| `SecretStore` | omitted or `RuntimeConfig` | store namespace | forbidden (CEL) | store namespace | store namespace | accepted only if it equals the store namespace; otherwise rejected |
| `SecretStore` | `ClusterRuntimeConfig` | cluster | forbidden (CEL) | store namespace | store namespace | accepted only if it equals the store namespace; otherwise rejected |
| `ClusterSecretStore` | omitted or `ClusterRuntimeConfig` | cluster | required (CEL) | that namespace | caller (ES/PS) namespace: referent authentication | honoured |
| `ClusterSecretStore` | `RuntimeConfig` | rejected (CEL) | – | – | – | – |

This is v1's referent-authentication rule moved one object down: one `ClusterSecretStore` and one provider CR in an admin namespace serve every tenant namespace, each with its own `Secret` or `ServiceAccount`. A CR whose references all carry explicit namespaces is the non-referent case (one identity for every caller). `conditions` on the `ClusterSecretStore` continue to gate which caller namespaces may use it. The SDK applies `credential_namespace` for the provider middleware; a provider middleware that derives a namespace from anything else fails conformance.

**Who rejects what.** The core cannot see inside the provider CR, so the explicit-namespace rule is enforced by the **provider middleware**: a reference that carries a namespace other than the CR's own, used through a `SecretStore` (`allow_explicit_credential_namespace: false`), is refused by the provider middleware with `FAILED_PRECONDITION` and the error code `ExplicitNamespaceNotAllowed`; a namespace equal to the CR's own is accepted, as v1 accepts it today, so an inline spec converts unchanged. Because a `SecretStore` is validated with its own namespace as `credential_namespace`, this surfaces at store validation as `Ready=False / ProviderValidationFailed` with the error code `ExplicitNamespaceNotAllowed`, before any `ExternalSecret` is touched. The core's part is limited to what it can see: the store-level rules in the table and the CEL rules above. What happens when a provider middleware does not honour its part is covered in [PROTOCOL.md](./PROTOCOL.md) "Contract enforcement".

### Status on the store

Unchanged fields, new reasons on the `Ready` condition for out-of-process stores: `ProviderRuntimeDisabled` (flag off), `RuntimeNotFound`, `RuntimeNotReady`, `ProviderConfigNotServed`, `ProviderUnreachable`, `ProviderAuthenticationFailed` (the provider middleware rejected the core's identity), `ProviderValidationFailed`, `DeferredValidation` (`Ready=True`: a `ClusterSecretStore` whose provider CR has credential references without a namespace cannot have those checked without a caller, so validation is deferred to each caller's use and the store stays usable, with no flood gating; v1 reports the same situation as `ValidationUnknown`). `status.capabilities` is projected from the provider middleware's capability strings.


### Out-of-process generators (`generators.external-secrets.io/v1alpha1`) *(new)*

There is no new generator kind. Every existing generator kind
(`Password`, `ECRAuthorizationToken`, `VaultDynamicSecret`, ...) gains two
optional fields, `runtimeRef` and `providerConfig`, with the same types and
rules as on a `SecretStore`. A generator that sets them is served by a
provider middleware through the `Generate` and `Cleanup` operations of the one
provider interface ([PROTOCOL.md](./PROTOCOL.md) P2, P12). One that keeps its inline fields runs in process exactly as today.

The point is that no `ExternalSecret` or `PushSecret` changes. They keep
referencing the generator by `generatorRef`; moving it out of process edits
only the generator object.


```yaml
# generators.external-secrets.io/v1alpha1 VaultDynamicSecret, moved out of process.
# Every generator kind gets the same two fields at spec.runtimeRef and
# spec.providerConfig, ClusterGenerator included (below): the same place as on a store.
apiVersion: generators.external-secrets.io/v1alpha1
kind: VaultDynamicSecret
metadata:
  name: db-creds
  namespace: team-a
spec:
  # --------------------------------------------- inline (in-process) fields
  # path, method, provider, ...: unchanged. CEL: all of them must be empty when
  #   providerConfig is set. Fields that are required today become optional in the
  #   schema and required by CEL when providerConfig is absent, so every manifest
  #   that is valid today stays valid.

  # -------------------------------------------------- out-of-process (new)
  # runtimeRef: optional. Same type, default and rules as SecretStore.spec.runtimeRef.
  #   CEL: set if and only if providerConfig is set.
  #   kind: RuntimeConfig (default, resolved in metadata.namespace) | ClusterRuntimeConfig
  runtimeRef:
    kind: ClusterRuntimeConfig
    name: vault
  # providerConfig: optional. The same union as on SecretStore; gvkRef is the only
  #   member in milestone 1.
  providerConfig:
    gvkRef:
      # apiVersion, kind, name: required.
      #   kind must be in the runtime config's status.serves, else ProviderConfigNotServed.
      #   The core does not compare it with this object's kind.
      apiVersion: provider.external-secrets.io/v1alpha1
      kind: VaultDynamicSecret
      name: db-creds
      # namespace: FORBIDDEN (CEL on every namespaced generator root); the
      #   configuration is in metadata.namespace.
status:
  # New on every generator kind, ClusterGenerator included. Written by the generator
  # controller. With providerConfig, from Validate. Ready reasons are
  # the store reasons (see "Status on the store"): ProviderRuntimeDisabled,
  # RuntimeNotFound, RuntimeNotReady, ProviderConfigNotServed, ProviderUnreachable,
  # ProviderAuthenticationFailed, ProviderValidationFailed, and DeferredValidation for a
  # ClusterGenerator, whose credentials resolve in the caller's namespace.
  # With inline fields: no Ready condition (nothing is validated, as today), and
  # Deprecated=True once a provider middleware serves this kind (see "Deprecating inline generators").
  conditions:
  - type: Ready
    status: "True"
    reason: Valid
```

`ClusterGenerator` gets them, but does not get fully-featured cluster-scoped approach (e.g. no namespace restriction). The idea is to not implement every single feature from a ClusterSecretStore into the existing ClusterGenerator, and instead just provide a way for users to migrate away without changing the `ExternalSecret/PushSecret` manifests.

```yaml
apiVersion: generators.external-secrets.io/v1alpha1
kind: ClusterGenerator
metadata:
  name: db-creds
spec:
  kind: VaultDynamicSecret               # unchanged: which generator this is
  # generator: the inline union. Optional in the schema from now on.
  #   CEL: exactly one of spec.generator or spec.providerConfig.
  # ------------------------------------------------- out-of-process (new)
  # Same fields, same place as on a SecretStore / ClusterSecretStore.
  runtimeRef:
    kind: ClusterRuntimeConfig           # default here; CEL: RuntimeConfig is not allowed
    name: vault
  providerConfig:
    gvkRef:
      apiVersion: provider.external-secrets.io/v1alpha1
      kind: VaultDynamicSecret
      name: db-creds
      namespace: external-secrets-system # CEL: required on ClusterGenerator
```

Because `ClusterGenerator` embeds the per-kind spec types in its union, the
two fields also appear inside every member
(`spec.generator.vaultDynamicSecretSpec.providerConfig`, ...). That is a side
effect of reusing the types, not a second way to configure it: CEL forbids
them there, and `spec.runtimeRef` / `spec.providerConfig` is the only path.

It keeps v1's `ClusterGenerator` semantics: credential references resolve in
the namespace of the calling `ExternalSecret` or `PushSecret`, and an explicit
namespace on a reference is never honoured. Serving that needs the provider middleware's
opt-in cross-namespace `ClusterRole`, as a referent `ClusterSecretStore` does.

The `ExternalSecret` is the one it was before the migration:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: db
  namespace: team-a
spec:
  refreshInterval: 1h
  target:
    name: db
  dataFrom:
  - sourceRef:
      generatorRef:
        apiVersion: generators.external-secrets.io/v1alpha1
        kind: VaultDynamicSecret
        name: db-creds
```

Scope rules. They apply only to generators that set `providerConfig`; inline
generators keep v1's rules.

| Generator | `runtimeRef.kind` | `providerConfig.gvkRef.namespace` | Configuration lives in | Credential references resolve in | Explicit namespace on a credential reference |
| --- | --- | --- | --- | --- | --- |
| namespaced kind | omitted or `RuntimeConfig` (generator namespace), or `ClusterRuntimeConfig` | forbidden (CEL) | generator namespace, which is the caller's | generator namespace | accepted only if it equals the generator namespace; otherwise refused or ignored by the provider middleware, never read |
| `ClusterGenerator` | omitted or `ClusterRuntimeConfig`; `RuntimeConfig` rejected (CEL) | required (CEL) | that namespace | caller namespace, as in v1 | accepted only if it equals the caller namespace; otherwise refused or ignored by the provider middleware, never read |

**Flood gate.** With `--enable-flood-gate` (the default), an `ExternalSecret`
or `PushSecret` whose out-of-process generator is not `Ready` is not
reconciled, exactly as for a store.

Store fields that do not belong to a generator object (`controller`,
`refreshInterval`, `retrySettings`) are not added. The generator controller
re-validates on the store's default interval, and calls to the provider middleware use the
store's default retries.

CEL rules, generated by one marker per generator type so that all kinds stay
alike:

| Where | Rule | Message |
| --- | --- | --- |
| every generator spec type | `has(self.runtimeRef) == has(self.providerConfig)` | `runtimeRef` and `providerConfig` must be set together |
| every generator spec type | `!has(self.providerConfig) \|\| (<no inline field is set>)`, with the kind's inline fields listed; a field with a schema default counts as unset while it equals that default ([VALIDATION.md](./VALIDATION.md) G2) | inline fields must be empty when `providerConfig` is set |
| every generator spec type | `has(self.providerConfig) \|\| (<the kind's formerly required fields are set>)` | the old schema-required fields, now required by CEL |
| `providerConfig` | `MinProperties=1`, `MaxProperties=1` (schema, not CEL) | exactly one member of `providerConfig` must be set |
| every namespaced generator root | `!has(self.spec) \|\| !has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| !has(self.spec.providerConfig.gvkRef.__namespace__)` | `providerConfig.gvkRef.namespace` is not allowed on a generator |
| `ClusterGeneratorSpec` | `has(self.generator) != has(self.providerConfig)` | exactly one of `spec.generator` or `spec.providerConfig` must be set |
| `ClusterGeneratorSpec` | `has(self.runtimeRef) == has(self.providerConfig)` | `runtimeRef` and `providerConfig` must be set together |
| `ClusterGenerator` root | `!has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| has(self.spec.providerConfig.gvkRef.__namespace__)` | `spec.providerConfig.gvkRef.namespace` is required on `ClusterGenerator` |
| `ClusterGenerator` root | `!has(self.spec.runtimeRef) \|\| !has(self.spec.runtimeRef.kind) \|\| self.spec.runtimeRef.kind != 'RuntimeConfig'` | `ClusterGenerator` may only reference a `ClusterRuntimeConfig` |
| `ClusterGenerator` root, one rule per union member | `!has(self.spec.generator) \|\| !has(self.spec.generator.<member>) \|\| (!has(self.spec.generator.<member>.runtimeRef) && !has(self.spec.generator.<member>.providerConfig))` | use `spec.runtimeRef` and `spec.providerConfig` on a `ClusterGenerator` |

What the core does:

- **One generic generator controller** reconciles every generator kind,
  `ClusterGenerator` included (one watch per kind, one code path). For an
  out-of-process generator it calls `Validate` on create, on
  update and on the default interval, and writes `status`. For an inline one it writes nothing until deprecation
  starts. The `ExternalSecret` and `PushSecret` controllers apply the flood
  gate.
- **Dispatch on the spec, not the kind.** `pkg/register/generators.go` keeps
  every in-tree generator. When the resolved spec has `providerConfig`, the
  resolver hands the call to one core generator that calls the provider middleware instead
  of the in-tree code. A `ClusterGenerator` with `spec.providerConfig` is
  dispatched the same way, before `clusterGeneratorToVirtual` (which only
  applies to the inline union), and its `RequestContext.source` names the
  `ClusterGenerator`.
- **`GeneratorState`.** `spec.resource` records the generator as it was at
  `Generate` time, and `spec.state` records the provider middleware's opaque state.
  `Cleanup` is sent to the provider middleware and configuration recorded there. The core
  writes the `GeneratorState` before every out-of-process `Generate` on a
  configuration that advertises `Cleanup`, and uses
  its uid as the operation id, so a lost response can be retried or cleaned up
  without minting twice ([PROTOCOL.md](./PROTOCOL.md) "Generating and cleaning
  up"). `GeneratorState` is the storage layer for that operation id. A
  configuration without `Cleanup` gets no `GeneratorState` at all: nothing is
  revoked, so there is nothing to store. The one schema change is that
  `GeneratorState.spec.state` becomes optional.
- **Behind the same flag**, `--experimental-enable-provider-runtime`. With the
  flag off, a generator that sets `providerConfig` is admitted but fails every
  call with `ProviderRuntimeDisabled`, and reports it in its status.
- **RBAC.** The core gains `update` on the `/status` of every generator kind;
  it already reads them. Providers get no RBAC on `generators.external-secrets.io`:
  the request carries what they need.

#### Deprecating inline generators

The migration path is the store's, applied to generators:

1. **Opt in.** With the flag on, a user installs the provider middleware and runs
   `esoctl migrate generator <kind>/<name>`. It writes the provider
   configuration and edits the generator to `runtimeRef` + `providerConfig`,
   keeping its name, so nothing that references it changes. Inline and
   out-of-process generators run side by side.
2. **Warn.** Once a provider chart for a kind is published, the generator
   controller sets `Deprecated=True` on every inline generator of that kind and
   emits a warning event naming the provider middleware to install and the `esoctl`
   command to run. Nothing else changes; the generator keeps working in
   process. A `ClusterGenerator` is warned the same way, by its `spec.kind`,
   and `esoctl migrate generator` converts it too: it moves the inline member
   out to a provider configuration and sets `spec.runtimeRef` and
   `spec.providerConfig`.
3. **Move to `SecretStore`.** When the v1 store API is deprecated ("Migration",
   step 3), generators move to `SecretStore`: a store whose configuration
   advertises `Generate` can be used to generate. `ExternalSecret`
   and `PushSecret` manifests then have to change to reference the store, and
   the release notes and the `Deprecated` condition announce it ahead of time.
   The wire contract does not change; only `RequestContext.source` becomes the
   store. `ClusterGenerator` users move to a `ClusterSecretStore` at this step,
   which brings the store rules with it: referent authentication and
   `conditions`.

Deprecation strategy for the whole Provider V2 move will be discussed on future documents.

### Examples

One scenario throughout: the AWS provider runs once in `external-secrets-system`; tenants `team-a` and `team-b` consume it.

`ExternalSecret` stays as it is today:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: app-config
  namespace: team-a
spec:
  secretStoreRef:
    name: aws-prod                   # kind defaults to SecretStore
  data:
  - secretKey: password
    remoteRef:
      key: /team-a/prod/db/password
```

**A namespaced store: the tenant owns configuration and credentials.**

```yaml
apiVersion: provider.external-secrets.io/v1alpha1
kind: SecretsManager
metadata:
  name: aws-prod
  namespace: team-a
spec:
  region: eu-central-1
  role: arn:aws:iam::123456789012:role/team-a-prod
  auth:
    jwt:
      serviceAccountRef:
                name: app-secrets            # no namespace; a namespace other than team-a here is REJECTED BY THE PROVIDER
---
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: aws-prod
  namespace: team-a
spec:
  runtimeRef:
    kind: ClusterRuntimeConfig       # the shared provider middleware; explicit because a SecretStore
    name: aws                        # defaults to a RuntimeConfig in its own namespace
  providerConfig:
    gvkRef:
      apiVersion: provider.external-secrets.io/v1alpha1
      kind: SecretsManager
      name: aws-prod                   # namespace forbidden: always team-a
```

On the wire: `provider_config = {SecretsManager, aws-prod, team-a}`, `context.caller_namespace = team-a`, `context.credential_namespace = team-a`, `allow_explicit_credential_namespace = false`. The provider middleware mints a token for `team-a/app-secrets`.

**A referent `ClusterSecretStore`: one store, one CR, each tenant's own identity.**

```yaml
apiVersion: provider.external-secrets.io/v1alpha1
kind: SecretsManager
metadata:
  name: aws-shared
  namespace: external-secrets-system # the ONE configuration object
spec:
  region: eu-central-1
  auth:
    jwt:
      serviceAccountRef:
        name: app-secrets            # no namespace: resolved in the CALLER's namespace
        audiences: [sts.amazonaws.com]
---
apiVersion: external-secrets.io/v1
kind: ClusterSecretStore
metadata:
  name: aws-referent
spec:
  runtimeRef:
    name: aws                        # defaults to ClusterRuntimeConfig
  providerConfig:
    gvkRef:
      apiVersion: provider.external-secrets.io/v1alpha1
      kind: SecretsManager
      name: aws-shared
      namespace: external-secrets-system   # REQUIRED on ClusterSecretStore: where the CR lives
  conditions:
  - namespaceSelector:
      matchLabels:
        aws-access: "true"
---
# What each tenant provides: a ServiceAccount carrying its own cloud identity. Nothing else.
apiVersion: v1
kind: ServiceAccount
metadata:
  name: app-secrets
  namespace: team-b
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/team-b-prod
---
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: db
  namespace: team-b
spec:
  secretStoreRef:
    kind: ClusterSecretStore
    name: aws-referent
  data:
  - secretKey: password
    remoteRef:
      key: /team-b/prod/db
```

On the wire for team-b: `provider_config = {SecretsManager, aws-shared, external-secrets-system}`, `context.caller_namespace = team-b`, `context.credential_namespace = team-b`, `allow_explicit_credential_namespace = true`. The provider middleware loads the one CR and mints a token for `team-b/app-secrets`. Three hundred namespaces, one CR, one store. The store reports `Ready=True` with reason `DeferredValidation`, where a referent `ClusterSecretStore` reports `ValidationUnknown` today. The v1 manifest of the same store migrates by moving its `spec.provider.aws` block into this CR, unchanged. Provider RBAC: `serviceaccounts/token` across the served namespaces (the chart's opt-in `ClusterRole`).

**A non-referent `ClusterSecretStore`: one identity for every caller.**

```yaml
apiVersion: provider.external-secrets.io/v1alpha1
kind: SecretsManager
metadata:
  name: aws-platform
  namespace: external-secrets-system
spec:
  region: eu-central-1
  role: arn:aws:iam::123456789012:role/eso-platform-reader
  auth:
    jwt:
      serviceAccountRef:
        name: eso-provider-aws
        namespace: external-secrets-system   # explicit: the same identity for every caller
---
apiVersion: external-secrets.io/v1
kind: ClusterSecretStore
metadata:
  name: aws-platform
spec:
  runtimeRef:
    name: aws
  providerConfig:
    gvkRef:
      apiVersion: provider.external-secrets.io/v1alpha1
      kind: SecretsManager
      name: aws-platform
      namespace: external-secrets-system
  conditions:
  - namespaces: [team-a, team-b]
```

On the wire from team-a: `credential_namespace = team-a` and `allow_explicit_credential_namespace = true`, but the reference carries `namespace: external-secrets-system`, so the provider middleware uses `external-secrets-system/eso-provider-aws` for every caller. This store validates fully (`Ready=True`, `Valid`). Provider RBAC: one `Role` in `external-secrets-system`.

**A namespace-scoped ESO install** (ESO and the provider chart are installed in `team-a` with `Role`s only, so they cannot read a cluster-scoped `ClusterRuntimeConfig`):

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: RuntimeConfig
metadata:
  name: aws
  namespace: team-a
spec:
  endpoint:
    address: provider-aws.team-a.svc:8443
```

| Actor | Namespaced store | Referent `ClusterSecretStore` | Non-referent `ClusterSecretStore` |
| --- | --- | --- | --- |
| Platform team | `ClusterRuntimeConfig` | runtime config, CR `aws-shared`, the store | runtime config, CR `aws-platform`, the store |
| Tenant | CR `aws-prod`, `SecretStore`, a `ServiceAccount` | one `ServiceAccount` | nothing |
| Provider RBAC (example; each provider middleware declares the set its backend needs) | `serviceaccounts/token` in served namespaces | cluster-wide `serviceaccounts/token` (opt-in) | one `Role` in `external-secrets-system` |

## *(new)* User experience comparison

| | v1 inline (today) | Option 3 (this design) | Option 1 (#5527) | Option 2 (direct ref) |
| --- | --- | --- | --- | --- |
| Objects a store author writes | `SecretStore` (+ credentials `Secret`) | `SecretStore` + provider CR (+ credentials `Secret`) | `Provider` + provider CR | provider CR |
| Objects a platform admin writes once per provider | – | `(Cluster)RuntimeConfig` (shipped by the chart) | `Provider.spec.address` per store | Service labels |
| `ExternalSecret`/`PushSecret` changes | – | none | `secretStoreRef.kind` on every one | `secretStoreRef.apiVersion/kind` on every one |
| `kubectl get secretstore` still shows readiness | yes | yes | no (new kind) | no |
| Multi-tenancy | `ClusterSecretStore.conditions` | same, plus namespaced runtime configs | re-implemented on `Provider` | per provider |
| Debugging path | describe store | describe store → describe runtime config → provider logs | describe provider → ... | describe provider CR |

## *(new)* Install requirements

Default path (`tls.issuer: Managed` with `auth.clientCertificate`), per provider: the provider middleware's Helm chart installs its CRD(s), a `Deployment`, a `Service`, a `ServiceAccount`, a namespaced `Role`/`RoleBinding` (for example: read its own CRs; read Secrets/ServiceAccounts in the namespaces it serves; the exact rules are each provider middleware's to declare, to be detailed on further documents), a pod-certificate volume from the ESO signer, a `(Cluster)RuntimeConfig`, and optionally a `NetworkPolicy`. On the ESO side: `providerRuntime.enabled=true` turns on the controller flag, the two runtime config CRDs, RBAC for them, and the ESO signer. No Secret is written for any certificate; no cert-manager, no new operator. Pod certificates need Kubernetes 1.37 ([AUTHENTICATION.md](./AUTHENTICATION.md)).

cert-manager path (`tls.issuer: External`): the user (or the provider chart, when `certManager.enabled`) creates a server `Certificate` for the provider middleware and a client `Certificate` whose Secret the runtime config references through `auth.clientCertificate.secretRef`. The ESO signer does nothing for that runtime config.

IPC path (`endpoint.socket`): no Service, no certificates, no signer. The provider image is referenced from the ESO chart as a sidecar (`providerRuntime.sidecars`), which also renders the runtime config. Development compositions (`HTTP(dev)`, `HTTPS(dev)`) additionally need the controller flag `--experimental-allow-insecure-provider-transport`; the chart exposes it as `providerRuntime.allowInsecureTransport` and refuses to render it unless `providerRuntime.enabled` is also set.

## *(new)* Migration

1. **Semantic migration inside `v1`.** Users replace `spec.provider.<name>` with `spec.providerConfig` + `spec.runtimeRef` and create the provider CR. `esoctl migrate store` reads a v1 store and emits the provider CR and the edited store, keeping names so no `ExternalSecret` changes. Both forms work for as long as `v1` is served; a cluster can run in-process and out-of-process stores side by side.
   Generators follow the same path without touching any `ExternalSecret`: `esoctl migrate generator` edits the generator object itself (see "Deprecating inline generators").
2. **Chart-managed runtime configs.** Installing a provider chart creates its `(Cluster)RuntimeConfig`, so the documented path is "install the provider middleware, point the store at it".
3. **Clean cut from `v1` to `v2`.** Once users can migrate inside `v1`, `external-secrets.io/v2` `SecretStore` and `ClusterSecretStore` are served next to `v1`, with `runtimeRef` and `providerConfig` required and `spec.provider` not accepted. There is no `v2alpha1`: the fields are the ones already used in `v1`. The same release marks `v1` as deprecated in the CRD, so the API server warns on every use of it, and that is what deprecates `spec.provider`. Stores that still use it keep working. When no store uses it any more, stored objects are rewritten as `v2` and `v1` is removed, and `spec.provider` goes with it: no field is ever removed from `v1` while it is served.
   Serving both versions needs no conversion webhook, but the `v2` schema has to keep `spec.provider` as an opaque field that a CEL rule rejects, until `v1` is removed. Without it, the API server drops the field when it reads an unmigrated store as `v2`. `kubectl` uses `v2` by default, so even a `kubectl annotate` would delete the user's configuration. With it, that write is rejected and nothing is lost. An unmigrated store can then only be changed through `v1`, so the controller reads and writes stores as `v1` until `v1` is removed.
4. **Deprecation** of in-process providers follows PR #7124 and `DEPRECATING.md`; not part of this design.

Rejected: a "compatibility mode" where a `v1` store keeps `spec.provider` and adds `runtimeRef`, with the core serialising the inline spec over the wire. #6245 implemented and then removed it: it keeps the union in the core forever and it is a by-value contract with the confused-deputy problem (to be detailed on further documents).

## Open Questions *(updated with answers)*

1. How do we handle provider authentication? Should it be configured on the outer layer or provider-specific CR?
   **Answer:** on the provider CR. Authentication is provider-specific (IRSA, Workload Identity, token, ...), so its schema belongs to the provider. The core contributes only the namespace resolution rules above and passes the resolved namespace in `RequestContext`.
2. What happens when a provider middleware needs to expose custom status conditions?
   **Answer:** on its own CR, written by its own (optional) controller. The core never writes provider CR status and the provider middleware never writes ESO status ([VALIDATION.md](./VALIDATION.md) "Who writes what"). The store's `Ready` condition carries the `Validate` error code and the request id; the provider middleware's own text stays in its logs ([PROTOCOL.md](./PROTOCOL.md) "Error and warning codes").
3. How do we version provider-specific APIs independently from ESO Core?
   **Answer:** they are separate CRDs in separate groups, shipped by the provider chart, with types in the provider module. The core references them by `apiVersion/kind/name` strings only.
4. Can we provide a middle-ground solution that combines benefits of both approaches?
   **Answer:** Option 3 is that middle ground: the common fields and scoping stay on the store (Option 1's benefit) and the provider middleware owns its schema with no cluster-scoped variants (Option 2's benefit), without touching `ExternalSecret`.
5. Why does the provider configuration reference live on the `SecretStore` and not on the `RuntimeConfig`?
   **Answer:** tenancy. `RuntimeConfig` and `ClusterRuntimeConfig` are privileged objects: they say which endpoint the core dials and with which client identity, so only whoever installs ESO and the provider middlewares may write them. If the runtime config also named the provider configuration, every store author would need a runtime config of their own, or write access to a shared one. The split follows the two personas: the platform team owns *where* a provider middleware runs (`runtimeRef`), the store author owns *what* it is configured with (`providerConfig`).
6. Why do provider configuration objects exist at all, instead of one provider middleware deployment per configuration?
   **Answer:** so that one provider middleware deployment serves every configuration. The runtime config names a deployment, and each store names the configuration that deployment should use for its calls. Without a separate configuration object, every region, account or role would need its own deployment, `Service`, certificates and runtime config.

Let's consider multiple cases:

1) The deployer of the provider middleware does not want its users to request a config for "teamA" or "teamB" -> It's possible, just use the deployer-provided `runtimeA` or `runtimeB`.
2) If the deployer of runtime does want to deploy a provider middleware with multiple profiles/configs (`teamA-profile` and `teamB-profile`), it wants to allow team A to request `teamA-profile` (but not `teamB-profile`). With this model, as team A has access to write a `teamA` `SecretStore` in the namespace(s) known for teamA, then the platform admin can validate whether Team A's `SecretStore` refering to a config is valid. If the GVK is namespace based, a ns check might be enough! But all that validation is left to the admin, and the behaviour is self-service.

Without runtimeRef containing config, we are _tying_ the RBAC to case 1 only.

7. Why is `providerConfig` a struct with a `gvkRef` member, rather than a plain reference or a string?
   **Answer:** so the API can grow. A GVK reference is how Kubernetes users already name an object, and it is enough for milestone 1. Providers that keep their configuration elsewhere may later want to name it by key (`keyRef`), by identifier (`uuidRef`) or by selector (`labelSelector`). Each can become a new member of the union without changing existing stores. The core forwards whichever member is set and never interprets it, so the kind behind a `gvkRef` can be anything the provider middleware understands, including a v1 `Secret` or `ConfigMap`.
8. Why is there a namespaced `RuntimeConfig` at all?
   **Answer:** for ESO installs scoped to a single namespace. Such an install runs with `Role`s only and cannot read a cluster-scoped object, so a `ClusterRuntimeConfig` would be unusable there. In a cluster-wide install, `ClusterRuntimeConfig` is the normal case. The namespaced variant is no less privileged: it decides what the core dials, including a Unix socket on the controller's file system.
9. Are generators covered?
   **Answer:** yes, without a new kind. Every existing generator kind, `ClusterGenerator` included, gains `runtimeRef` and `providerConfig`, so existing `ExternalSecret` and `PushSecret` manifests keep working while the generator moves out of process (see "Out-of-process generators" above). When the v1 store API is deprecated, generators move to `SecretStore` and `ClusterSecretStore`, and manifests change then. On the wire, generation is the `Generate` and `Cleanup` operations of the one provider interface ([PROTOCOL.md](./PROTOCOL.md) P2, P12).
