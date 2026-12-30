# Validation Boundaries and Object Ownership

This document says which component validates what for out-of-process
providers, who may write which object, and what a provider middleware may read
from the Kubernetes API. It answers issue #7214. The short version: there are
three layers, and nothing this design adds uses the ESO webhook. CEL validates
manifests, the ESO core validates requests and responses on the contract, and
the provider middleware validates its own manifests and every request ESO
sends it. Every object has
exactly one writer, and provider middlewares never touch ESO's own CRDs.

## The three layers

```mermaid
flowchart LR
    U[kubectl apply] --> L1["1. API server<br/>CRD schema + CEL<br/>(manifests)"]
    L1 -->|admitted| ETCD[(stored)]
    ETCD --> L2["2. ESO core controllers<br/>references, scope,<br/>contract requests and responses"]
    L2 -->|contract call| L3["3. Provider middleware<br/>its own manifests,<br/>authN + authZ of ESO's request"]
    L1 -.->|rejected| R1[request refused with the rule's message]
    L2 -.->|failed| R2[status.conditions + event, requeue]
    L3 -.->|error code| R3[core writes the store,<br/>generator or ES/PS status]
```

| Layer | Runs | Validates | On failure |
| --- | --- | --- | --- |
| 1. Kubernetes API server (CRD schema and CEL) | on every create and update, always, for every client | **Manifests.** ESO's CRDs, with the rules in "CEL rules ESO adds" and the ones that exist today. A provider middleware's own CRDs too, if it ships any and chooses to write rules. Shape, enums, required fields, mutual exclusion, cross-field rules, parse checks (durations, regexes) | request rejected with the rule's message |
| 2. ESO core controllers | at reconcile, and around every contract call | **Requests and responses.** References and scope (runtime config exists and is `Ready`, namespace rules, `ClusterSecretStore.conditions`), what the call may be (served kind, advertised capability), what the request carries (a consistent `RequestContext`, filtered annotations, deadline, size), and what comes back (`Resolved`, codes, sizes). Contract violations are caught here ([PROTOCOL.md](./PROTOCOL.md) "Contract enforcement") | `status.conditions` and an event; requeue; `ContractViolation` on the runtime config |
| 3. Provider middleware | on every call it receives | **Its own manifests, however it wants** (CEL on its CRDs, its own webhook, checks in `Validate`, or none for configuration kept outside Kubernetes), and **ESO's request**: authentication of the core, consistency of `RequestContext`, the credential-namespace rule, and authorization on `RequestContext` | a contract error code; the core turns it into a store or generator condition, or an `ExternalSecret` / `PushSecret` error |

Nothing this design adds goes through the ESO admission webhook:
out-of-process stores, runtime configs and generators with `providerConfig` are
validated by CEL alone ("The ESO webhook").

## Layer 1: manifests, in CEL

Every rule that depends only on the object being written is a CRD rule: an
OpenAPI marker (`enum`, `pattern`, `minLength`, `maxItems`, `format`, `default`)
or an `x-kubernetes-validations` CEL expression. The API server enforces them
for every client. They cannot be disabled, they need no ESO pod to be running,
and they fail with a message that names the field.

- **ESO's CRDs.** ESO owns the rules for `external-secrets.io` and
  `generators.external-secrets.io`. The full list of rules this design adds is
  in "CEL rules ESO adds". Existing rules stay as they are.
- **Provider CRDs.** A provider middleware owns the rules for its own group.
  CEL is the recommended way, and the SDK's generated CRDs carry the same kind
  of rules ESO's do. It is not required: a provider middleware may use a
  webhook of its own, check in `Validate`, or keep its configuration outside
  Kubernetes where no admission applies (PROTOCOL.md P1). ESO never sees those
  rules.
- **What CEL cannot see** stays out of layer 1: whether a referenced object
  exists, whether a runtime is reachable, whether credentials work. Those are
  layers 2 and 3.

## Layer 2: requests and responses, in the core

The core does not validate provider configuration; it never reads it. It
validates the call: what it may send, and what it gets back.

**Before a call:**

1. The object passed layer 1. The core takes coordinates only from it.
2. `runtimeRef` resolves to an existing, `Ready` runtime config of the right
   scope (API.md "Resolution and scope rules").
3. For a `ClusterSecretStore`, `conditions` admit the caller namespace.
4. The configuration kind is in the runtime config's `status.serves`, and the
   operation is in the configuration's `Capabilities`. A call that cannot
   succeed is never sent. That is not a provider middleware error: the core
   reports it on the object that asked, as `ProviderConfigNotServed` or
   `store does not support <Operation>`.
5. The `RequestContext` is built by the core and matches the table in
   PROTOCOL.md "Request context": the credential namespace and the
   explicit-namespace flag are computed per call, annotations are filtered to
   `provider.external-secrets.io/`.
6. The call carries exactly the entries in [PROTOCOL.md](./PROTOCOL.md) "Call
   metadata" (P11: request id, deadline from the runtime config's
   `spec.timeout`, and the bearer token only with `serviceAccountToken`
   auth), and at most 16 MiB.

**After a call:**

1. The code is one of the contract's codes; anything else is `Unknown`. A
   rejected handshake is `Unauthenticated`; a server the core cannot verify is
   `TLSConfigFailed` and no call is sent.
2. The response is at most 16 MiB.
3. `Resolved` is present on every response that needs it, and every reported
   credential namespace obeys the call's rule. Anything else is a contract
   violation: the runtime config goes `Ready=False / ContractViolation` and calls
   to it stop (PROTOCOL.md "Contract enforcement").
4. A `Validate` answer with an unset result is treated as `Internal`, never as
   valid.
5. For `Generate`, state returned for a configuration without the `Cleanup`
   capability (a stateless generator) is ignored; with `Cleanup`, it is stored
   unchanged.
6. `Describe` is answered on the pinned or negotiated version, or the runtime
   config is `IncompatibleProtocol`.
7. Only codes reach status and events: the contract code, the error code from
   the closed list (`ErrorUnknown` for anything else), warning codes
   (`WarningUnknown` for anything else) and the request id. Provider text is
   dropped.

## Layer 3: the provider middleware

The provider middleware is the only party that can see inside its
configuration and the only party that can see the request arrive. It validates
both.

**Its own manifests, however it wants.** Its CRD schema and CEL reject
malformed objects at admission, if it ships CRDs. `Validate` checks the
configuration end to end: it exists, it is well formed, the credentials it
references resolve, the backend is reachable and up, and the backend accepts
those credentials. That is the definition of a good provider middleware
(PROTOCOL.md "Configuration"); the core does not depend on any provider
meeting it, because every call still handles its own errors. It answers `VALID` or
`UNKNOWN` plus warnings, or an error code (PROTOCOL.md "Errors"). A provider
middleware that keeps its configuration outside Kubernetes has no CRD layer,
so `Validate` and its own store are its only checks.

**`Validate` checks one configuration completely, whenever it can.** The
core expects nothing less. A provider configuration is always namespaced, and
when its credential references resolve to the same identity whoever calls, it
is fully deterministic: validating it once tells the core what every call
through it will find. That covers every configuration behind a `SecretStore`
or a namespaced generator, and every configuration behind a
`ClusterSecretStore` whose credential references carry their namespace.

Referent authentication is the one exception, and it is kept exactly as v1
has it, so that every v1 referent manifest migrates by moving its
`spec.provider` block into its own CR: one configuration shared through a
`ClusterSecretStore` (or a `ClusterGenerator`), where some credential
resolves in each caller's namespace. What counts is where a reference
resolves, not whether it names a namespace: through a `ClusterSecretStore`,
references without a namespace resolve in the caller's; through a
`ClusterGenerator`, every reference does, because explicit namespaces are
refused or ignored (PROTOCOL.md P9). Without a caller there is nothing to
resolve them in, so the provider middleware checks everything else and
answers `UNKNOWN`. The core reports `Ready=True` with
reason `DeferredValidation` and applies no flood gate; each caller's
credentials are checked when that caller uses the store, and failures surface
on that caller's `ExternalSecret` or `PushSecret`.

**Users see `Validate` where they see it today.** The store controller calls
`Validate` on every reconcile and on `refreshInterval`, as it calls
`client.Validate()` today, and writes the answer into the `SecretStore` or
`ClusterSecretStore` status: `Ready=True` with reason `Valid`, `Ready=True`
with `DeferredValidation` for a referent `ClusterSecretStore` (v1 calls it
`ValidationUnknown`), or `Ready=False` with `ProviderValidationFailed`, the
error code and the request id. Warning codes become events on the store. The
provider middleware's own text never reaches status or events; it stays in
its log under the request id (PROTOCOL.md "Error and warning codes"). Nothing about this surface changes when
a provider moves out of process; only the code that answers moves. Generators
with `providerConfig` get the same surface on their own status, which
generators do not have today.

**ESO's request, before anything else:**

1. **Authentication.** The caller is the ESO core: the client certificate in the
   handshake, the bearer token's issuer, subject, audience and expiry, or the container
   boundary over IPC (PROTOCOL.md "Authentication"). An unauthenticated call is
   refused with `Unauthenticated` before the configuration is even read.
2. **Consistency.** The `RequestContext` matches the table in PROTOCOL.md
   "Request context"; otherwise `InvalidArgument`.
3. **The credential-namespace rule.** References resolve only where the call
   allows; an explicit namespace that is not allowed is refused
   (`FailedPrecondition` / `ExplicitNamespaceNotAllowed`) or, for generators,
   ignored (PROTOCOL.md P9).
4. **Authorization.** Whether this request may touch this secret, decided on
   `RequestContext`: the requesting object and the store or generator it came
   through, their labels and their `provider.external-secrets.io/`
   annotations. Rules live wherever the provider middleware keeps them (its own
   CRDs, a file, a policy engine). A refusal is `PermissionDenied`. The default is
   to allow every authenticated request (PROTOCOL.md P8).

## Matrix per object

| Object | Layer 1 (CRD and CEL) | Layer 2 (ESO core) | Layer 3 (provider middleware) |
| --- | --- | --- | --- |
| `SecretStore` / `ClusterSecretStore` with `spec.providerConfig` | "Stores" below | runtime config exists and is `Ready`; kind in `status.serves`; scope rules; `conditions`; flood gate; `Validate` into status; `Capabilities` into status; `Resolved` checks | its configuration, its credentials, the backend; authN and authZ of the request |
| `RuntimeConfig` / `ClusterRuntimeConfig` | "Runtime configs" below | `Managed`: the address is a Service DNS name, in the same namespace for a `RuntimeConfig`; insecure compositions need `--experimental-allow-insecure-provider-transport`, else `InsecureTransportNotAllowed`; `protocol: http` needs the same flag, else `ProtocolNotSupported`; issuers and `auth` mechanisms the controller flags do not allow give `AuthMethodNotAllowed`; TLS bundle loads; health check; version negotiation or pin into `status.protocolVersion`, else `IncompatibleProtocol`; `Describe` into `status.serves` and `status.maintenance` | answers `Describe` and the health check; authenticates the core |
| generator kinds with `providerConfig` | "Generators" below | runtime config exists and is `Ready`; kind in `status.serves`; `Generate`/`Cleanup` advertised; `Validate` into `Ready` with the store reasons; flood gate | as for stores |
| provider configuration (e.g. `SecretsManager`) | the provider middleware's schema and CEL, if any; none when the configuration lives outside Kubernetes | none: ESO never reads it | `Validate`; every call loads and checks the configuration again (cached per uid and generation) |
| `ExternalSecret` | "ExternalSecret" below | store or generator readiness, capability gating, request building and response checks | not applicable |
| `PushSecret` | unchanged | as for `ExternalSecret` | not applicable |

## CEL rules ESO adds

Every rule below is a `+kubebuilder:validation:XValidation` marker, so the CRD
YAML is generated and covered by the CRD snapshot tests. "Where" names the Go
type the marker sits on: a spec-level type when the rule reads only the spec,
the root type when it needs to know the kind or reach `metadata`. Rules that
exist today are not repeated.

Two CEL details apply to every rule. `namespace` is a CEL reserved word, so a
field named `namespace` is written `__namespace__`, as Kubernetes requires.
And `has()` guards only its last field: reading a child of an absent optional
field is an evaluation error, which rejects the object. Every rule therefore
checks each optional parent before its children (for example `spec` on a
`UUID`, which may omit it).

### When each rule lands

| Set | Rules | Lands | Why |
| --- | --- | --- | --- |
| Before v2 | E1–E11, S1, S2 | in the webhook-to-CEL cleanup, before v2 work starts | They copy the webhook's checks onto fields that exist today. v2 does not depend on them; removing the webhook does. |
| With v2 | S3–S9, R1–R20, G1–G10 | in the v2 PRs that add the fields they check | They validate fields v2 adds: `providerConfig`, `runtimeRef`, the runtime configs, and out-of-process generators. S3 also replaces the schema's `required` on `spec.provider`. |

The two sets touch the same Go types but never the same fields, so they do
not contradict each other; landing the first set early only avoids merge
conflicts on those types.

### ExternalSecret

These are the webhook's `ExternalSecret` checks, one for one, in CEL, so the
webhook can be removed without losing them. Until it is, both give the same
verdict. They land before v2 ("When each rule lands").

| # | Where | Rule | Message |
| --- | --- | --- | --- |
| E1 | `ExternalSecretSpec` | `(has(self.data) && size(self.data) > 0) \|\| (has(self.dataFrom) && size(self.dataFrom) > 0)` | either data or dataFrom should be specified |
| E2 | `ExternalSecretTarget` | `!(self.deletionPolicy == 'Delete' && self.creationPolicy in ['Merge', 'None', 'CreateOrMerge'])` | deletionPolicy=Delete must not be used when the controller doesn't own the secret. Please set creationPolicy=Owner |
| E3 | `ExternalSecretTarget` | `!(self.deletionPolicy == 'Merge' && self.creationPolicy == 'None')` | deletionPolicy=Merge must not be used with creationPolicy=None. There is no Secret to merge with |
| E4 | `ExternalSecretTemplate` | `!has(self.type) \|\| self.type != 'bootstrap.kubernetes.io/token'` | template.type=bootstrap.kubernetes.io/token is not allowed |
| E5 | `ExternalSecretTemplate` | `!has(self.type) \|\| self.type != 'kubernetes.io/service-account-token' \|\| !has(self.metadata) \|\| !has(self.metadata.annotations) \|\| !('kubernetes.io/service-account.name' in self.metadata.annotations)` | template.type=kubernetes.io/service-account-token with annotation kubernetes.io/service-account.name is not allowed |
| E6 | `ExternalSecretTemplate` | `!has(self.type) \|\| self.type != 'kubernetes.io/service-account-token' \|\| !has(self.templateFrom) \|\| !self.templateFrom.exists(t, t.target.lowerAscii() == 'annotations')` | template.type=kubernetes.io/service-account-token with templateFrom target=Annotations is not allowed |
| E7 | `ExternalSecretTarget` | `(has(self.manifest) && !(self.manifest.apiVersion == 'v1' && self.manifest.kind == 'Secret')) \|\| !has(self.template) \|\| !has(self.template.templateFrom) \|\| self.template.templateFrom.all(t, t.target.lowerAscii() in ['', 'data', 'annotations', 'labels'])` | templateFrom target is not allowed when targeting a Secret, must be one of Data, Annotations or Labels |
| E8 | `ExternalSecretDataFromRemoteRef` | `has(self.find) \|\| has(self.extract) \|\| has(self.sourceRef)` | either extract, find, or sourceRef must be set to dataFrom |
| E9 | `ExternalSecretDataFromRemoteRef` | `[has(self.find), has(self.extract), has(self.sourceRef) && has(self.sourceRef.generatorRef)].filter(x, x).size() <= 1` | extract, find, or generatorRef cannot be set at the same time |
| E10 | `StoreGeneratorSourceRef` | `has(self.storeRef) \|\| has(self.generatorRef)` | generatorRef or storeRef must be set when using sourceRef in dataFrom |
| E11 | `ExternalSecretSpec` | `(has(self.target) && self.target.deletionPolicy != 'Retain') \|\| !has(self.data) \|\| self.data.all(d, self.data.exists_one(e, e.secretKey == d.secretKey))` | duplicate secretKey found |

`creationPolicy` and `deletionPolicy` default to `Owner` and `Retain`, and
`templateFrom[].target` to `Data`. Structural defaulting runs before
validation, so the rules read them without `has()` guards. E11 is quadratic in
`spec.data`, so it needs a bound for the API server's cost estimate:
`maxItems` on `spec.data` and `maxLength` on `secretKey`.

### Stores

S1 and S2 mirror the webhook's generic store checks, for the same reason as
the `ExternalSecret` rules, and land with them, before v2. The rest are the `providerConfig` / `runtimeRef`
rules from [API.md](./API.md); they are CEL-only from the start.

| # | Where | Rule | Message |
| --- | --- | --- | --- |
| S1 | `ClusterSecretStoreCondition` | `!has(self.namespaceRegexes) \|\| self.namespaceRegexes.all(r, type(''.matches(r)) == bool)` | namespaceRegexes must be valid regular expressions |
| S2 | `SecretStoreSpec` | `!has(self.refreshInterval) \|\| (type(self.refreshInterval) == int ? self.refreshInterval >= 0 : duration(self.refreshInterval) >= duration('0s'))` | refreshInterval must be a non-negative number of seconds or a duration such as 5m |
| S3 | `SecretStoreSpec` | `has(self.provider) != has(self.providerConfig)` | exactly one of spec.provider or spec.providerConfig must be set |
| S4 | `SecretStoreSpec` | `!(has(self.provider) && has(self.runtimeRef))` | spec.runtimeRef must be empty when spec.provider is set |
| S5 | `SecretStoreSpec` | `!has(self.providerConfig) \|\| has(self.runtimeRef)` | spec.runtimeRef is required when spec.providerConfig is set |
| S6 | `ProviderConfig` | `MinProperties=1`, `MaxProperties=1` (schema marker) | exactly one member of providerConfig must be set |
| S7 | `SecretStore` root | `!has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| !has(self.spec.providerConfig.gvkRef.__namespace__)` | spec.providerConfig.gvkRef.namespace is not allowed on SecretStore |
| S8 | `ClusterSecretStore` root | `!has(self.spec.runtimeRef) \|\| !has(self.spec.runtimeRef.kind) \|\| self.spec.runtimeRef.kind != 'RuntimeConfig'` | ClusterSecretStore may only reference a ClusterRuntimeConfig |
| S9 | `ClusterSecretStore` root | `!has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| has(self.spec.providerConfig.gvkRef.__namespace__)` | spec.providerConfig.gvkRef.namespace is required on ClusterSecretStore |

S1 and S2 rely on CEL evaluation errors: `matches()` with an invalid pattern
and `duration()` with an invalid string fail to evaluate, and the API server
rejects the object with the parse error. `type(...) == bool` keeps the
evaluation from being short-circuited away. S1 needs `maxItems` and
`maxLength` on `namespaceRegexes` for the cost estimate.

### Runtime configs

From [API.md](./API.md) "Transport compositions", plus the new fields. The
first eight, and R18, sit on the shared spec type, the rest on the root types.

| # | Where | Rule | Message |
| --- | --- | --- | --- |
| R1 | `RuntimeConfigSpec` | `has(self.endpoint.address) != has(self.endpoint.socket)` | exactly one of endpoint.address or endpoint.socket must be set |
| R2 | `RuntimeConfigSpec` | `!has(self.endpoint.socket) \|\| !has(self.tls) \|\| !(has(self.tls.enabled) && self.tls.enabled)` | a socket endpoint does not use TLS |
| R3 | `RuntimeConfigSpec` | `!has(self.endpoint.socket) \|\| !has(self.auth) \|\| (!has(self.auth.clientCertificate) && !has(self.auth.serviceAccountToken))` | a socket endpoint has no client authentication |
| R4 | `RuntimeConfigSpec` | `!has(self.auth) \|\| (!has(self.auth.clientCertificate) && !has(self.auth.serviceAccountToken)) \|\| !has(self.tls) \|\| !has(self.tls.enabled) \|\| self.tls.enabled` | client authentication requires TLS |
| R5 | `RuntimeConfigSpec` | `!has(self.tls) \|\| [has(self.tls.caBundle), has(self.tls.caRef), has(self.tls.insecureSkipVerify) && self.tls.insecureSkipVerify].filter(x, x).size() <= 1` | at most one of caBundle, caRef, insecureSkipVerify |
| R6 | `RuntimeConfigSpec` | `!has(self.tls) \|\| !has(self.tls.issuer) \|\| self.tls.issuer != 'External' \|\| has(self.tls.caBundle) \|\| has(self.tls.caRef) \|\| (has(self.tls.insecureSkipVerify) && self.tls.insecureSkipVerify)` | the External issuer needs a way to verify the server |
| R7 | `RuntimeConfigSpec` | `!has(self.tls) \|\| (has(self.tls.issuer) && self.tls.issuer == 'External') \|\| (!has(self.tls.caBundle) && !has(self.tls.caRef) && !(has(self.tls.insecureSkipVerify) && self.tls.insecureSkipVerify))` | the Managed issuer provides the server CA itself |
| R8 | `RuntimeConfigSpec` | `!has(self.auth) \|\| !has(self.auth.clientCertificate) \|\| (has(self.auth.clientCertificate.secretRef) == (has(self.tls) && has(self.tls.issuer) && self.tls.issuer == 'External'))` | clientCertificate.secretRef is required with the External issuer and forbidden with Managed |
| R9 | `RuntimeConfigSpec` | `!has(self.maxConnectionAge) \|\| duration(self.maxConnectionAge) >= duration('1m')` | maxConnectionAge must be at least 1m |
| R10 | `RuntimeConfigSpec` | `!has(self.refreshInterval) \|\| duration(self.refreshInterval) >= duration('0s')` | refreshInterval must not be negative |
| R11 | `RuntimeConfigSpec` | `!has(self.timeout) \|\| duration(self.timeout) > duration('0s')` | timeout must be positive |
| R12 | `RuntimeConfigSpec.protocolVersion` | `pattern: ^v[0-9]+((alpha\|beta)[0-9]+)?$` (schema marker) | a contract version such as v1alpha1 |
| R13 | `RuntimeConfig` root | `!has(self.spec.auth) \|\| !has(self.spec.auth.clientCertificate) \|\| !has(self.spec.auth.clientCertificate.secretRef) \|\| !has(self.spec.auth.clientCertificate.secretRef.__namespace__)` | clientCertificate.secretRef.namespace is not allowed on RuntimeConfig |
| R14 | `RuntimeConfig` root | `!has(self.spec.tls) \|\| !has(self.spec.tls.caRef) \|\| !has(self.spec.tls.caRef.__namespace__)` | caRef.namespace is not allowed on RuntimeConfig |
| R15 | `RuntimeConfig` root | `!has(self.spec.endpoint.socket)` | endpoint.socket is only allowed on ClusterRuntimeConfig |
| R16 | `ClusterRuntimeConfig` root | `!has(self.spec.auth) \|\| !has(self.spec.auth.clientCertificate) \|\| !has(self.spec.auth.clientCertificate.secretRef) \|\| has(self.spec.auth.clientCertificate.secretRef.__namespace__)` | clientCertificate.secretRef.namespace is required on ClusterRuntimeConfig |
| R17 | `ClusterRuntimeConfig` root | `!has(self.spec.tls) \|\| !has(self.spec.tls.caRef) \|\| has(self.spec.tls.caRef.__namespace__)` | caRef.namespace is required on ClusterRuntimeConfig |
| R18 | `RuntimeConfigSpec` | `!has(self.auth) \|\| !has(self.auth.serviceAccountToken) \|\| !has(self.tls) \|\| !has(self.tls.insecureSkipVerify) \|\| !self.tls.insecureSkipVerify` | a ServiceAccount token is never sent to an unverified server |
| R19 | `RuntimeConfig` root | `!has(self.spec.auth) \|\| !has(self.spec.auth.serviceAccountToken) \|\| !has(self.spec.auth.serviceAccountToken.audience)` | serviceAccountToken.audience is only allowed on ClusterRuntimeConfig |
| R20 | `ClusterRuntimeConfig` root | `!has(self.spec.auth) \|\| !has(self.spec.auth.serviceAccountToken) \|\| !has(self.spec.auth.serviceAccountToken.audience) \|\| !self.spec.auth.serviceAccountToken.audience.startsWith('runtimeconfig/')` | serviceAccountToken.audience must not take the runtimeconfig/ form of a namespaced runtime config |

### Generators

From [API.md](./API.md) "Out-of-process generators". The per-kind rules are
generated by one marker per generator spec type, so every kind stays alike.

| # | Where | Rule | Message |
| --- | --- | --- | --- |
| G1 | every generator spec type | `has(self.runtimeRef) == has(self.providerConfig)` | runtimeRef and providerConfig must be set together |
| G2 | every generator spec type | `!has(self.providerConfig) \|\| (<no inline field is set>)`, listing the kind's inline fields; a field with a schema default counts as unset while it equals that default (`!has(self.length) \|\| self.length == 24`) | inline fields must be empty when providerConfig is set |
| G3 | every generator spec type | `has(self.providerConfig) \|\| (<the kind's formerly required fields are set>)` | the formerly schema-required fields, now required by CEL |
| G4 | `ProviderConfig` | `MinProperties=1`, `MaxProperties=1` (schema marker, shared with S6) | exactly one member of providerConfig must be set |
| G5 | every namespaced generator root | `!has(self.spec) \|\| !has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| !has(self.spec.providerConfig.gvkRef.__namespace__)` | providerConfig.gvkRef.namespace is not allowed on a generator |
| G6 | `ClusterGeneratorSpec` | `has(self.generator) != has(self.providerConfig)` | exactly one of spec.generator or spec.providerConfig must be set |
| G7 | `ClusterGeneratorSpec` | `has(self.runtimeRef) == has(self.providerConfig)` | runtimeRef and providerConfig must be set together |
| G8 | `ClusterGenerator` root | `!has(self.spec.providerConfig) \|\| !has(self.spec.providerConfig.gvkRef) \|\| has(self.spec.providerConfig.gvkRef.__namespace__)` | spec.providerConfig.gvkRef.namespace is required on ClusterGenerator |
| G9 | `ClusterGenerator` root | `!has(self.spec.runtimeRef) \|\| !has(self.spec.runtimeRef.kind) \|\| self.spec.runtimeRef.kind != 'RuntimeConfig'` | ClusterGenerator may only reference a ClusterRuntimeConfig |
| G10 | `ClusterGenerator` root, one rule per union member | `!has(self.spec.generator) \|\| !has(self.spec.generator.<member>) \|\| (!has(self.spec.generator.<member>.runtimeRef) && !has(self.spec.generator.<member>.providerConfig))` | use spec.runtimeRef and spec.providerConfig on a ClusterGenerator |

G2 has to tolerate schema defaults. The API server fills defaults (for
example `Password`'s `length: 24` and `encoding: raw`) before it runs CEL, and
CEL cannot tell a defaulted value from a typed one. So a defaulted field is
treated as unset while it holds its default. A user who types the default
next to `providerConfig` is accepted too, which is harmless: the
out-of-process path never reads inline fields. The defaults themselves stay,
because removing them would change the v1 generator CRDs.

### Rollout notes for the rules

- **Existing objects.** A new rule does not touch objects already stored; it
  runs when they are next written. CRD validation ratcheting (GA since
  Kubernetes 1.33, below every version ESO supports) skips a failing rule when
  the value the rule sits on (its `self`) is unchanged by the update. That
  value is the whole type in "Where", not only the fields the rule reads. A
  rule on `ExternalSecretSpec` (E1, E11) or on a root type therefore runs again
  on any change inside that spec or object: an `ExternalSecret` with duplicate
  keys cannot have only its `spec.refreshInterval` changed. Rules on narrower
  types (E2–E10) run again only when something under that type changes.
  Status updates do not change the spec, so the controller keeps reconciling
  such objects.
- **Objects the webhook never saw.** E1–E11, S1 and S2 reject nothing the
  webhook accepts. An object stored while the webhook was disabled, failing
  open or down may break them, and its next write within the rule's scope is
  refused with the rule's message, which names the field to fix. The fix goes
  in the same write as the intended change. The release notes list the new
  rules so users can check their manifests before upgrading.
- **Cost.** The API server estimates the worst-case cost of each rule from the
  schema and refuses a CRD whose rules can exceed the budget. Rules that
  iterate a list (E11, S1, E6, E7) need `maxItems` on the list and `maxLength`
  on the strings they compare or parse. The bounds are part of the PR that adds
  each rule.
- **Messages.** Every rule has a static `message` matching today's webhook
  error, so tooling and docs that quote those errors keep working. Rules that
  rely on evaluation errors (S1, S2) surface the parse error itself.

## The ESO webhook

Nothing this design adds goes through it. For a store with
`spec.providerConfig`, `validateStore` returns before calling any provider
(the early return the proof of concept already has), so the webhook runs only
its generic checks. Runtime configs and generators have no webhook, and get
none. E1–E11, S1 and S2 put the webhook's generic checks into CEL.

Eventually the in-process providers will be removed, and the ESO webhook with
them.

## Who writes what

| Object or field | Writer | Never written by |
| --- | --- | --- |
| `SecretStore.status`, `ClusterSecretStore.status` | ESO core | provider middleware, users |
| `(Cluster)RuntimeConfig.status` | ESO core (runtime config controller) | provider middleware |
| generator `.status` | ESO core (generator controller) | provider middleware |
| `ExternalSecret.status`, `PushSecret.status`, generated target `Secret`s and manifests | ESO core | provider middleware |
| `GeneratorState` (including the provider middleware's opaque state) | ESO core | provider middleware |
| provider configuration `.status` | the provider middleware's own controller, if it has one | ESO core |
| `Managed` pod certificates and their keys, and the ESO signer's CA Secret and `ClusterTrustBundle` | the kubelet (certificates, from the ESO signer); the ESO signer (its CA and trust bundle) | core controller, provider middleware |
| `External`-issuer TLS Secrets (`auth.clientCertificate.secretRef`, `tls.caRef`) | the user or cert-manager | ESO |
| remote secrets in the backend | the provider middleware, when the core calls `PushSecret` or `DeleteSecret` | ESO core directly |

Information flows from a provider middleware to the core only through call
responses, and the core decides what lands in ESO status.

## Provider access to the Kubernetes API

The provider middleware's chart grants its access. The model below is not
set in stone: the permission groups, and the flags that select them, are
decided during implementation.

**One `Role` per permission group, each behind a chart flag.** The chart
installs the `Role` of each group whose flag is on and binds it to the
provider middleware's ServiceAccount. Configuration access and credential
access are listed separately, because they live in different namespaces: a
`ClusterSecretStore` or `ClusterGenerator` points at a configuration in
`providerConfig.gvkRef.namespace` (often ESO's own namespace), while its
credentials resolve in each tenant namespace. Candidate groups:

- its own configuration kinds: `get`, `list` and `watch`, in every namespace
  that holds its configurations. This group covers only its own kinds, so
  granting it in ESO's namespace does not open ESO's Secrets;
- credential Secrets: `get` on `secrets`, for the credential references inside
  its configuration, in every namespace it serves credentials in;
- workload identity: `get` on `serviceaccounts` and `create` on
  `serviceaccounts/token`;
- its own CRD's `/status`: `update` and `patch`, if it runs a controller;
- token review (optional): `create` on `tokenreviews`, only for a provider
  middleware that checks ServiceAccount tokens with `TokenReview` rather than
  offline. That resource is cluster-scoped, so this group is the one
  `ClusterRole` the chart needs when the flag is on.

The groups are separate `Role`s rather than one `ClusterRole` assembled by
aggregation. Aggregation (`aggregationRule`) exists only on `ClusterRole`s,
and an aggregated role is built from whatever `ClusterRole`s carry its label,
so what the provider middleware ends up holding is not visible in its chart.
Separate `Role`s keep every grant explicit and per namespace, and the deployer
turns on only the groups each provider middleware needs.

**Named credentials, opt-in.** By default the credential groups cover every
Secret and ServiceAccount in a served namespace. The chart can restrict them
to named credentials with `resourceNames`, which works for `get` on `secrets`
and for `create` on `serviceaccounts/<name>/token`. Restricting is opt-in,
because every new credential then needs a change to the chart values.

**Cross-namespace, opt-in.** Serving referent `ClusterSecretStore`s or
`ClusterGenerator`s, where credentials resolve in the caller's namespace,
needs the credential groups as a `ClusterRole`. The chart exposes that as an
explicit opt-in (README Q2). It carries its own risk: RBAC has no deny rule,
so a cluster-wide grant reaches every namespace, and it cannot be narrowed
with `resourceNames` without listing every tenant's credentials.

**Risk: serving ESO's own namespace.** The model assumes the provider
middleware does not serve the namespace ESO runs in. Where it does, for
example when ESO is installed as one controller per namespace, the default
credential `Role` there covers every Secret in that namespace, ESO's own
included. The mitigation is to restrict that namespace's groups to the named
credentials. The cross-namespace `ClusterRole` always reaches ESO's namespace.

**Chart warning.** When the cross-namespace `ClusterRole` is enabled, or the
credential groups are left unrestricted (the default), the chart's install
notes print a generic warning, and nothing more specific:

> Please make sure you are securing provider boundaries with admission
> policies, network policies and RBAC according to your risk appetite.

Forbidden, by not being granted:

- anything in `external-secrets.io` and `generators.external-secrets.io`;
- `list` and `watch` on `secrets` cluster-wide (it uses `get` by name);
- write access to `secrets`. A provider middleware whose backend *is*
  Kubernetes, like the `kubernetes` provider, writes to its target cluster with
  the credentials in its configuration. That is backend access, not ESO
  access: those credentials are separate from ESO's own and can be isolated
  from them;
- the ESO signer's CA Secret, which lives in the ESO namespace.
  This holds while the provider middleware does not serve that namespace with
  unrestricted credential groups and has no cross-namespace `ClusterRole`
  (the two risks above).

The core's RBAC changes the other way round. It gains `runtimeconfigs`,
`clusterruntimeconfigs` and their `/status`, and `update` on the `/status` of
the generator kinds in `generators.external-secrets.io`, which it already
reads, and `create` on `serviceaccounts/token` for its own ServiceAccount
only, for `serviceAccountToken` auth. It gains nothing for provider CRDs. The PoC's grant of
`get/list/watch` on `provider.external-secrets.io/fakes` to the core is
removed.

## Defaults

- `runtimeRef.kind` omitted: the controller resolves a `RuntimeConfig` in the
  object's namespace for a `SecretStore` or a namespaced generator, and a
  `ClusterRuntimeConfig` for a `ClusterSecretStore` or `ClusterGenerator`. The
  resolved kind and name appear in the `Ready` condition message. There is no
  mutating webhook.
- `RuntimeConfig.spec.tls` omitted: `{enabled: true, issuer: Managed}` for an
  `address` endpoint, `{enabled: false}` for a `socket`.
- `RuntimeConfig.spec.auth` omitted: `{clientCertificate: {}}` for an address
  with TLS, nothing for a socket.
- `RuntimeConfig.spec.protocol` omitted: `grpc`.
- `RuntimeConfig.spec.timeout` omitted: 30 seconds.
- `RuntimeConfig.spec.refreshInterval` omitted or 0: the controller's
  `--store-requeue-interval` (5 minutes by default), as for stores.
- `RuntimeConfig.spec.maxConnectionAge` omitted: 1 hour.
- Credential references without a namespace inside a provider configuration:
  resolved in the `credentialNamespace` the core sends. That is the store's
  namespace for a `SecretStore`, the caller's namespace for a
  `ClusterSecretStore` (referent authentication) and a `ClusterGenerator`,
  and the generator's own namespace for a namespaced out-of-process
  generator. An explicit namespace on a reference is honoured through a
  `ClusterSecretStore`, and otherwise only when it equals
  `credentialNamespace` ([PROTOCOL.md](./PROTOCOL.md) P9).

## Why the layers are drawn this way

- **V1. Rules that depend only on the object's content live in the CRD.**
  Required fields, enums, lengths, patterns, mutual exclusion, cross-field
  rules and parse checks are markers and CEL. The API server enforces them for
  every client, they cannot be bypassed, and no ESO component has to be
  running. The CRD's owner owns its rules: ESO for its groups, the provider
  middleware for its configuration CRDs.
- **V2. Nothing new depends on the ESO webhook.** A webhook is a second
  admission path that can be disabled (`webhook.create: false`), set to
  `failurePolicy: Ignore`, or be down, so nothing that matters could live only
  there, and the controller had to check everything again anyway. The objects
  this design adds are validated by CEL alone, and for out-of-process stores
  the webhook calls no provider code. Provider-aware checks never belonged in
  an ESO component: they run in the provider middleware.
- **V3. The core validates the call, never provider content.** It checks that
  `runtimeRef` resolves to an existing, `Ready` runtime config, that the kind is
  served and the operation advertised, the scope and namespace rules from
  [API.md](./API.md), `ClusterSecretStore.conditions` and the flood gate. It
  builds a consistent request and checks every response, so contract
  violations are caught where they happen. It never deserialises a provider's
  configuration and has no RBAC to read one.
- **V4. The provider middleware validates its own configuration and every
  request.** It is the only party that sees inside its configuration, so it
  validates that, however it chooses. It is the only party that sees the
  request arrive, so it authenticates the core, checks the `RequestContext`,
  applies the credential-namespace rule, and authorizes the request. The core
  surfaces its answers as conditions and errors, and checks its `Resolved`
  report on every response ([PROTOCOL.md](./PROTOCOL.md) "Contract
  enforcement"). It may run a controller for its own CRD and write status
  there; that is optional and invisible to the core.
- **V5. One writer per object.** ESO writes ESO objects. A provider middleware
  writes only its own objects' status. Nobody else writes anything.
- **V6. Provider middlewares have no access to ESO's CRDs.** The request
  carries the store or generator context by value (`RequestContext`), so a
  provider middleware never needs to look one up. The RBAC makes that
  impossible rather than merely discouraged.
- **V7. Fail closed on references, fail open on provider validation.** A store
  whose runtime config is missing or not `Ready` is `Ready=False`. A
  `ClusterSecretStore` or `ClusterGenerator` whose configuration has
  credential references that resolve in the caller's namespace cannot have
  them checked without a caller, so it reports
  `DeferredValidation` and stays usable. That is today's behaviour for referent
  authentication, under a clearer name.
- **V8. Deterministic defaults, in code the user can read.** Static defaults
  are CRD `default` markers. Defaults that depend on the enclosing object's
  kind (`runtimeRef.kind`) are applied by the controller when it resolves the
  reference, following a rule stated in [API.md](./API.md), not by a mutating
  webhook.

## Consequences

For the PoC code:

- Drop the `secretStoreDefaulter` and `clusterSecretStoreDefaulter` mutating
  webhooks added in #6710 (V8).
- Keep the early return in `validateStore` for `providerConfig` stores (V2),
  and move the `providerConfig` / `runtimeRef` consistency checks that #6710
  wrote in Go into CEL (S3–S9).
- Keep the controller-side `shouldDeferClusterStoreValidation` behaviour (V7).
- Remove `fakev2alpha1.AddToScheme` from the core, and the provider CRD RBAC
  from the core chart (V3, V6).
