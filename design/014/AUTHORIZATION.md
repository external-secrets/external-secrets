# Authorization for Out-of-Process Providers

This document defines how a provider middleware decides what an
authenticated caller may do. It decides at two levels: whether the caller may
use this runtime config at all, and whether a given request may touch a given
secret. It applies to both bindings ([PROTOCOL_GRPC.md](./PROTOCOL_GRPC.md),
[PROTOCOL_HTTP.md](./PROTOCOL_HTTP.md)).

How the caller proved who it is (a client certificate, a token, or both) is
[AUTHENTICATION.md](./AUTHENTICATION.md). Authorization works on what
authentication established: the identity in the client certificate, and the
claims in the token.

In short: the token's audience names the runtime config, and the provider
middleware accepts only the runtime configs it serves. Where there is no
token, the identity in the client certificate decides. Every request is then
authorized on its `RequestContext`, as before.

## The two levels

| Level | Question | Decided by | Default |
| --- | --- | --- | --- |
| Runtime config | May this caller act for this runtime config? | the token's audience, the client certificate's identity, or a mesh policy | the token's audience must be one the provider middleware accepts, and the client certificate must name the ESO core |
| Request | May this request read or write this secret? | the provider middleware's own policy on `RequestContext` ([PROTOCOL.md](./PROTOCOL.md) P8) | allow everything from an authorized caller |

The core does not authorize beyond namespace boundaries, as today. Everything
on this page is decided by the provider middleware, with the SDK doing the
common part.

## Runtime config level

### By the token's audience

With `auth.serviceAccountToken`, every token the core sends has one audience:
the runtime config it was minted for. The provider middleware accepts a call
only if that audience is one of the runtime configs it serves.

| Claim | The provider middleware checks |
| --- | --- |
| `aud` | it is exactly one of the audiences this provider middleware accepts |

`iss`, `sub` and `exp` are checked first, during authentication
([AUTHENTICATION.md](./AUTHENTICATION.md) "The core by token"). An audience
the provider middleware does not accept is `Unauthenticated`, as
[PROTOCOL.md](./PROTOCOL.md) "Authentication" defines it: on `Check` and
`Describe` the runtime config reports `Ready=False / AuthenticationFailed`
until the provider middleware's owner accepts it.

```mermaid
sequenceDiagram
    autonumber
    participant C as ESO core
    participant K as Kubernetes API (TokenRequest)
    participant P as Provider middleware

    C->>K: token for audience "clusterruntimeconfig/aws"
    K-->>C: signed token, valid for minutes
    C->>P: GetSecret + bearer token (over the authenticated transport)
    P->>P: authenticate: signature, iss, sub, exp
    P->>P: authorize: aud is an accepted runtime config?
    alt accepted
        P->>P: authorize the request on RequestContext (P8), then run it
        P-->>C: response
    else audience not accepted
        P-->>C: Unauthenticated
    end
```

**The audience.** It defaults to `<kind>/<namespace>/<name>` of the runtime
config, for example `runtimeconfig/team-a/aws` or `clusterruntimeconfig/aws`.
Including the kind and the namespace keeps `team-a/aws` and `team-b/aws`
apart.

- Only a `ClusterRuntimeConfig` may set `serviceAccountToken.audience` (CEL,
  R19 in [VALIDATION.md](./VALIDATION.md)). A tenant therefore cannot make the
  core mint a token for someone else's runtime config and send it to an
  endpoint the tenant controls.
- The override cannot take the `runtimeconfig/` form (CEL, R20), so a
  `ClusterRuntimeConfig` never shares a namespaced runtime config's audience,
  and the namespace rule below never applies to it.
- A provider middleware that serves several clusters does not need audiences
  that differ per cluster. It accepts audiences per trusted issuer, and each
  cluster is a different issuer with different keys: a token from cluster B
  for `clusterruntimeconfig/aws` fails against cluster A's issuer even though
  the audience string is the same. That holds as long as the clusters have
  distinct issuers ([AUTHENTICATION.md](./AUTHENTICATION.md) "Verifying the
  token"). The override stays for a `ClusterRuntimeConfig` whose provider
  middleware expects an audience of its own choosing.

**Who decides.** The accepted audiences are how the owner of a provider
middleware decides who may use it. By default, the provider chart lists one
audience: that of the `ClusterRuntimeConfig` it creates for the provider
middleware.

**Sharing a provider middleware.** By design, a provider middleware is shared
in one of two ways:

- **In the cluster**, through one `ClusterRuntimeConfig`. Any `SecretStore` or
  namespaced generator may use it, with its own namespace's configuration and
  credentials, and so may `ClusterSecretStore`s, whose `conditions` name the
  namespaces that may use them. The provider middleware accepts that one
  audience and tells tenants apart on `RequestContext`.
- **Outside the cluster**, a provider middleware run by someone else and reached
  by namespaced `RuntimeConfig`s, for example with "gRPC+TLS + ServiceAccount
  token". Its owner lists the audiences of the runtime configs it serves; any
  other is refused.

A namespaced `RuntimeConfig` is not a way to share a provider middleware in the
cluster. It is privileged, like a `ClusterRuntimeConfig` ([API.md](./API.md)),
and what it can reach depends on its issuer:

- **`Managed`**, whatever identity source the ESO chart uses (pod
  certificates, a cert-manager Secret or SPIFFE): only a Service in its own
  namespace. `Managed` presents the ESO core's own certificate, and the
  controller does not present it to another namespace's provider middleware
  on a tenant's behalf ([API.md](./API.md) "Transport compositions").
- **`External`**: any address, including a Service in another namespace. It
  presents its own certificate from `clientCertificate.secretRef`, or only a
  token, never the ESO core's. A provider middleware shared through a
  `ClusterRuntimeConfig` refuses it by default: it accepts the ESO core's
  certificate and its own `ClusterRuntimeConfig`'s audience, and a namespaced
  runtime config sends neither.

> **Warning:** sharing an in-cluster provider middleware between namespaced
> `RuntimeConfig`s is possible, but ESO cannot manage it, and we do not
> recommend it. Its owner lists each tenant's audience, and each tenant uses
> `issuer: External`: there are no `Managed` certificates, every tenant copies
> the server's CA into its own namespace and keeps it current, and the
> provider middleware's authentication must fit every tenant. Share it through
> a `ClusterRuntimeConfig` instead.

**A namespaced runtime config's token only works in its namespace.** The owner
of a `RuntimeConfig` can point it at a server of its own and collect the token
the core sends there. With the token-only composition, it could then replay
that token to an external provider middleware that serves several namespaced
runtime configs, with a `RequestContext` it made up, for example one that names
another namespace. The SDK prevents that: when the audience names a
namespaced runtime config (`runtimeconfig/<namespace>/<name>`), a call that
carries a `RequestContext` is accepted only if every namespace in it is that
namespace. `Check` and `Describe` carry none: they return health and the
served kinds, nothing that belongs to a tenant, so they are decided on the
audience alone. The source store or generator and `credentialNamespace` are
always compared: every `RequestContext` sent with a namespaced runtime config
has them, and one without them is `InvalidContext`. The requesting object and
`CallerNamespace` are compared when present; `Validate` and `Capabilities` have
no caller, so they are absent there and skipped, as in
[PROTOCOL.md](./PROTOCOL.md) "Request context". The SDK first checks the context against [PROTOCOL.md](./PROTOCOL.md)
"Request context" (`InvalidContext`, `InvalidArgument`); only a consistent
context reaches this rule. A mismatch here is `PermissionDenied`, not
`Unauthenticated`: the provider middleware knows who is calling, and refuses
the request.

> **Warning:** only provider middlewares built on the SDK get this check for
> free. A provider middleware that does not use the SDK must implement it
> itself; until it does, it is open to this replay, and fixing it is that
> provider middleware's responsibility, not ESO's.

The rule never refuses a legitimate call, because the API already guarantees
it: a namespaced `RuntimeConfig` is resolved only in the referencing object's
own namespace, a `ClusterSecretStore` cannot reference one, and a
`SecretStore`'s credentials resolve in its own namespace. A replayed token
therefore reaches only what its owner can already reach with an ordinary
`SecretStore` in that namespace. It cannot be used to collect another runtime
config's token either: R19 keeps a namespaced `RuntimeConfig` on its own
audience, and only cluster administrators can change a `ClusterRuntimeConfig`.

The threat analysis of these rules is to be addressed later in the threat
model.

### By the client certificate's identity

The client certificate names a workload: its SPIFFE ID, or a DNS name for
certificates without one. The SDK accepts only the identities in its allowed
clients, by default the ESO core's SPIFFE ID. A certificate that chains to the
trust bundle but names another workload is refused: with one CA for every
workload, the chain alone means only "a pod the signer approved".

Without a token ("mTLS only"), this is the whole runtime-config-level
decision: any runtime config whose calls arrive with an allowed certificate is
served. That fits a provider middleware that serves one runtime config, which
includes one shared in the cluster through a `ClusterRuntimeConfig`. An
external provider middleware that serves several namespaced runtime configs
needs the token to tell them apart.

### By a mesh policy

**Not implemented.** This describes one possible way to do it, not part of
this design.

Once a service mesh composition exists ([AUTHENTICATION.md](./AUTHENTICATION.md)
"Extending"), the mesh can authorize on its own certificates, for example with
Istio `AuthorizationPolicy` on the core's ServiceAccount. The provider
middleware then sees plaintext without a client certificate, so either the
token's audience or the mesh policy does the runtime-config-level decision.

### Not at all

A provider middleware whose authorization is done in front of it, for
example by a gateway that checks the token, sets `Authorization.Mode:
Disabled` in the SDK. The runtime config may still send the token for the
gateway to check.

## Request level

Unchanged ([PROTOCOL.md](./PROTOCOL.md) P8). Once the caller may use the
runtime config, the provider middleware decides whether this request may read
or write this secret, on the `RequestContext` it receives: the requesting
object, the source store or generator, the caller's namespace, labels and
annotations. It keeps those rules in its own CRDs, a configuration file or an
external policy engine, and refuses with `PermissionDenied`. A provider
middleware that wants a runtime config to be read-only says so here, keyed on
the audience.

## Data model

### Runtime config

`auth.serviceAccountToken` is the field [API.md](./API.md) defines; this
document gives its audience its meaning.

```go
type ServiceAccountTokenAuth struct {
	// Default: <kind>/<namespace>/<name> of the runtime config.
	// ClusterRuntimeConfig only (CEL, R19), never runtimeconfig/... (R20).
	Audience string
}
```

### Provider middleware (SDK)

```go
type AuthorizationConfig struct {
	// Required (default) or Disabled, for provider middlewares whose
	// authorization is done by a mesh policy or a gateway.
	Mode AuthorizationMode
	// The runtime configs this provider middleware serves, as token audiences,
	// per trusted issuer (AUTHENTICATION.md TrustedIssuer.Issuer). An audience
	// that names a namespaced runtime config is only accepted with a
	// RequestContext in that namespace; the SDK enforces it.
	Audiences []IssuerAudiences
	// SPIFFE IDs or DNS names the client certificate may carry.
	// Default: the ESO core's SPIFFE ID.
	AllowedClients []string
}

type IssuerAudiences struct {
	Issuer    string
	Audiences []string
}
```

The provider chart renders the defaults: the audience of the runtime config
the chart creates, and the ESO core's SPIFFE ID.

## Plugging in other tools

| I want to | Then |
| --- | --- |
| Share one provider middleware between tenants in the cluster | Point one `ClusterRuntimeConfig` at it. Tenants reference it from their own `SecretStore`s, or use a `ClusterSecretStore` limited with `conditions`. Limit which namespaces it serves, if needed, at the request level. |
| Share one provider middleware outside the cluster | List each tenant's runtime config audience in `Audiences`, and don't accept calls without a token: the certificate alone names no runtime config. A tenant whose runtime config is not listed is then refused. That is the provider middleware's configuration; ESO doesn't enforce it. |
| Make a runtime config read-only | Key a request-level rule on its audience in the provider middleware's own policy. |
| Authorize with a policy engine (OPA, Kyverno, Cedar) | Feed it the audience, the certificate identity and `RequestContext` at the request level. |
| Authorize with a gateway or a mesh policy instead | Set `Authorization.Mode: Disabled` in the SDK and keep the token for the gateway, or rely on the mesh policy once the mesh composition exists. |

## Extending

These are API changes, made the way [PROTOCOL.md](./PROTOCOL.md) "Extending
the contract" describes. None of them is part of this design yet.

### SPIFFE Broker API

Today the token's subject is the ESO core and its audience names the runtime
config. With the SPIFFE Broker API, SPIRE itself vouches for which object a
call is for: the core acts as a broker and asks SPIRE for a JWT-SVID on behalf
of a Kubernetes object, a `RuntimeConfig` or the `ExternalSecret` being
reconciled. The provider middleware can then authorize on an object identity
SPIRE attested, instead of on fields the core filled in.

What it adds over a token per runtime config:

- **A third party vouches for the object.** Today the requesting object in
  `RequestContext` is the core's word. With the Broker API, SPIRE signs a
  token naming the object (for example
  `spiffe://<trust-domain>/ns/team-b/externalsecret/app-config`), so the
  provider middleware can verify it and authorize with ordinary SPIFFE policy
  tooling.
- **A narrower token.** A token names one object, pinned by UID, instead of
  one runtime config. A copied token can be replayed only for that object.
- **A policy outside ESO.** SPIRE's registration entries decide which objects
  get an identity at all (for example only `ExternalSecret`s with a given
  label), and the core cannot get a token for any other.
- **A separate audit trail.** SPIRE records every object the core asked a
  token for, independently of ESO's own logs.

What it does not add: protection from a fully compromised core. The core may
read every `ExternalSecret`, so SPIRE's access check lets it ask for a token
for any of them.

- **API change.** A new member under `auth`, for example
  `auth.spiffeBroker: {}`, and the core's identity from SPIRE
  (`identity.source: SPIFFE`, [AUTHENTICATION.md](./AUTHENTICATION.md)).
- **Core.** It connects to the SPIRE agent's broker endpoint with its own
  X.509-SVID and sends a `KubernetesObjectReference` (`type: {group:
  external-secrets.io, plural: runtimeconfigs}`, namespace, name, UID). The
  answer is a JWT-SVID whose subject is that object's SPIFFE ID, with the
  runtime config as audience, as for every other token.
- **SPIRE.** The ESO core's SPIFFE ID is listed as a broker, allowed the
  Kubernetes object reference type. In SPIRE's enforced access policy, SPIRE
  checks with a `SubjectAccessReview` that the core may read the object before
  it issues anything. Registration entries decide which SPIFFE ID each object
  gets.
- **SDK.** Allowed subjects that are object SPIFFE IDs rather than the
  core's; the request-level policy can key on them.
- **Status.** The Broker API is incubating and SPIRE's implementation is
  experimental, so the member stays reserved until both are stable.
  [PROTOCOL.md](./PROTOCOL.md) "Extending the contract" works through the
  per-`ExternalSecret` variant.

### Mesh policies

See "By a mesh policy" above; it needs the mesh composition from
[AUTHENTICATION.md](./AUTHENTICATION.md) "Extending".

## Monitoring

```
# Provider middleware (SDK)
provider_authorization_rejections_total{level, reason}   # level: runtime_config | request
                                                         # reason: audience | client_identity | policy
```

Recommended alert: rejections for an audience or a client identity that is
expected to be accepted.

## Design decisions

### AZ1. The runtime config travels in the token's audience

- **Why:** pod certificates are per pod, so the core presents the same
  certificate to every provider middleware ([AUTHENTICATION.md](./AUTHENTICATION.md)
  AU1); the runtime config has to travel somewhere else. A token's audience is
  built for exactly that, and the API already had a place for it:
  `auth.serviceAccountToken`. It also works where certificates do not reach,
  such as a provider middleware outside Kubernetes.
- **Rejected, an audience in the pod certificate:** a pod certificate request
  can carry `userAnnotations` that a signer may turn into certificate content,
  but they are fixed in the pod spec and unverified. A new runtime config would
  need a new volume, and a restart of the core.
- **Rejected, a SPIFFE ID naming the runtime config:** the SPIFFE ID spec
  advises keeping claims that change, such as roles or access policy, out of
  the identity document. Which runtime config a call is for is such a claim.
- **Rejected, one CA per runtime config** (the previous revision of this
  design): it put the runtime config in which CA signed the client
  certificate; see AU1 for its costs.

### AZ2. One token per runtime config, not per operation

A token could be narrower: one audience for reads (`GetSecret`,
`GetSecretMap`, `GetAllSecrets`) and another for writes (`PushSecret`,
`DeleteSecret`), so a leaked read token could not write.

- **Why not:** the provider middleware already knows the operation and the
  requesting object from the call itself and `RequestContext`, and can
  authorize on them at the request level. A provider middleware that wants a
  runtime config to be read-only says so in its own policy, keyed on the
  audience, with no extra tokens. Per-operation tokens would multiply token
  requests, and the core holds every token anyway, so a compromised core gains
  nothing less. The only case they cover, a token copied in transit and
  replayed for another operation within its lifetime, is the case mTLS + token
  already closes.
- **Later:** object-level identity (the SPIFFE Broker API) is the step that
  does add information the provider middleware cannot get otherwise: which
  object the call is for, attested by SPIRE rather than stated by the core,
  in a token that cannot be replayed for any other object ("Extending").

### AZ3. Two levels, both in the provider middleware

The runtime config level (audience, certificate identity) and the request
level (`RequestContext`) are both the provider middleware's. The core keeps
enforcing namespace boundaries only (P8).

- **Why:** the provider middleware is the only party that sees both the caller
  and the backend, and different backends need different policies. The SDK
  does the runtime config level for every provider middleware, so only the
  request level is each provider middleware's own code.
