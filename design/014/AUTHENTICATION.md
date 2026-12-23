# Authentication for Out-of-Process Providers

This document defines how the ESO core and a provider middleware prove who
they are to each other. The provider middleware always proves itself with a
server certificate. The core proves itself with a client certificate, a
token, or both. The document covers where each credential comes from, how it
rotates, and what each side checks. It applies to both bindings
([PROTOCOL_GRPC.md](./PROTOCOL_GRPC.md), [PROTOCOL_HTTP.md](./PROTOCOL_HTTP.md)),
and it uses the runtime config fields [API.md](./API.md) defines: `tls.enabled`,
`tls.issuer`, `caBundle`, `caRef`, `serverName`, `auth.clientCertificate` and
`auth.serviceAccountToken`.

Authentication answers "who is on the other end?". What that caller may do,
whichever way it authenticated, is [AUTHORIZATION.md](./AUTHORIZATION.md).

In short: mutual TLS with pod certificates that the kubelet requests from the
ESO signer, mounts and rotates, plus a short-lived ServiceAccount token on
every call. Nothing is stored in a Secret and nothing in ESO renews anything.
Clusters that cannot use pod certificates use cert-manager, SPIRE or their own
PKI, or the token alone.

## Compositions

A runtime config combines a transport (`tls`) with zero or more client
mechanisms (`auth`). These are the compositions of "Transport compositions" in
API.md:

| Composition | `tls` | `auth` | How the core is authenticated | Production | Use it when |
| --- | --- | --- | --- | --- | --- |
| **mTLS + token** (what the provider charts render) | `{enabled: true, issuer: Managed}` | `{clientCertificate: {}, serviceAccountToken: {}}` | certificate and token | yes | in-cluster provider middlewares |
| **mTLS only** (the API default) | `{enabled: true, issuer: Managed}` | `{clientCertificate: {}}` | certificate | yes | the provider middleware serves one runtime config, or authorizes by certificate identity |
| **mTLS + token, external PKI** | `{enabled: true, issuer: External, caRef}` | `{clientCertificate: {secretRef}, serviceAccountToken: {}}` | certificate and token | yes | the cluster already runs cert-manager or a corporate PKI |
| **gRPC+TLS + ServiceAccount token** (token only) | `{enabled: true, issuer: External, caBundle}` | `{serviceAccountToken: {}}` | token | yes | the provider middleware runs outside Kubernetes, behind TLS from a public or corporate CA, or the cluster has no workload certificates |
| **IPC** | none (`endpoint.socket`) | none | the container boundary | yes | sidecar provider middlewares |
| **HTTPS(dev)**, **HTTP(dev)** | `auth: {}` over TLS, or `enabled: false` | none | nothing | development only | local development; needs `--experimental-allow-insecure-provider-transport` and sets `Insecure=True` |

`status.transport` reports the effective composition, as API.md defines it
(`grpc+mtls`, `grpc+mtls+token`, `grpc+tls+token`, `grpc+ipc`, ...).

### Controller flags

The cluster administrator decides which mechanisms the core accepts at all.
A runtime config that asks for something the flags do not allow gets
`Ready=False` with reason `AuthMethodNotAllowed`.

| Flag | Default | Effect |
| --- | --- | --- |
| `--provider-allowed-issuers` | `Managed,External` | the `tls.issuer` values runtime configs may use |
| `--provider-allowed-auth` | `clientCertificate,serviceAccountToken` | the `auth` mechanisms runtime configs may use |
| `--provider-require-service-account-token` | `false` | when `true`, every runtime config with an address must send a token, so "mTLS only" is refused |
| `--provider-token-expiration` | `10m` | the lifetime the core requests for each token. 10 minutes is the shortest the TokenRequest API accepts, so the core refuses a lower value; the API server may still shorten it to its `--service-account-max-token-expiration` |
| `--experimental-allow-insecure-provider-transport` | `false` | unchanged: allows the development compositions, which set `Insecure=True`, and `protocol: http` |

The ESO chart exposes them as values under `providerRuntime`.

## The server: what the core checks

Before it sends anything, the core checks that the server is the provider
middleware the runtime config names:

- the certificate chains to the trust bundle mounted into the core pod
  (`issuer: Managed`), or to `caBundle` / `caRef` (`issuer: External`);
- it matches `tls.serverName`, which defaults to the host part of
  `endpoint.address`.

Over a socket there is no TLS: the core trusts whatever listens on
`endpoint.socket`, which is why a socket is only accepted on a
`ClusterRuntimeConfig`. `insecureSkipVerify` skips the check and is
development only.

## The core by certificate

### `Managed`: pod certificates from the ESO signer

Kubernetes 1.37 made Pod Certificates GA: the kubelet generates a private key
for a pod, asks a named signer for a certificate through a
`PodCertificateRequest`, and mounts both into the pod as a projected volume.
The key never leaves the node and is never stored in a Secret or in etcd. The
kubelet rotates the certificate before it expires.

With `issuer: Managed`, the core and the provider middleware use their own
pod's certificate and trust bundle, mounted at install time. Nothing about
`Managed` lives in the runtime config beyond the issuer name: what `Managed`
means is an install-time choice on the ESO chart (`identity.source`), made
once for the whole installation. By default it is pod certificates from the
ESO signer; the alternatives are a mounted cert-manager Secret or SPIRE
("Clusters older than Kubernetes 1.37"). Each provider chart makes the same
choice for its server certificate, so both sides share a trust bundle.

Kubernetes ships no general-purpose signer yet, so ESO ships one: the **ESO
signer**, a new subcommand of the ESO binary with its own Deployment. It
replaces cert-controller for provider identity, with far less to do: it signs,
and the kubelet does everything else. It is a stopgap. Kubernetes plans
built-in signers (one for server certificates with Service DNS names, one for
SPIFFE client certificates), and when they ship, the charts point `signerName`
at them and the ESO signer is turned off. The ESO signer:

1. Generates its CA, or loads one the operator provides.
2. Publishes the CA certificate as a `ClusterTrustBundle` for its signer name.
3. Answers `PodCertificateRequest`s for its signer name. A request names the
   pod, its namespace, its ServiceAccount and its node. The signer checks them
   against its policy and either issues a certificate or denies the request.

Every certificate it issues carries the pod's SPIFFE ID as a URI SAN:

```
spiffe://<trust-domain>/ns/<namespace>/sa/<service-account>
```

A server certificate also carries DNS SANs for the Services that select the
pod, so the core can keep verifying `tls.serverName`. The signer adds a
Service's names only if that Service is in the pod's namespace and its
selector matches the pod.

Signer policy, from chart values:

- **Client certificates:** only the ESO core's ServiceAccount.
- **Server certificates:** pods in the namespaces listed in
  `signer.serverNamespaces`. An empty list means none: the chart does no
  lookups to guess them. `signer.allowAllServerNamespaces: true` issues server
  certificates in every namespace, ESO's own included. It is the unhardened
  mode, for development or clusters that accept the risk, and the chart
  prints its generic warning when it is on.

  Installing a provider middleware therefore includes adding its namespace to
  `signer.serverNamespaces` on the ESO chart: the provider chart cannot change
  another release's values. Until the namespace is listed, the signer denies
  the provider middleware's certificate request, records an event that names
  the namespace, and the pod does not start.
- **Lifetime:** 24 hours by default. The Pod Certificates API allows 1 hour to
  91 days.

The ESO core and each provider middleware mount two projected sources: their
own certificate, and the trust bundle that verifies the other side.

```yaml
volumes:
- name: provider-identity
  projected:
    sources:
    - podCertificate:
        signerName: external-secrets.io/provider-identity   # chart value
        keyType: ECDSAP256
        credentialBundlePath: credentials.pem               # key, then the chain
    - clusterTrustBundle:
        signerName: external-secrets.io/provider-identity
        labelSelector: {}
        path: trust-bundle.pem
```

```mermaid
sequenceDiagram
    autonumber
    actor Admin as Cluster admin
    participant K as Kubernetes API
    participant S as ESO signer
    participant KL as kubelet
    participant P as Provider middleware pod
    participant C as ESO core pod

    Admin->>K: helm install external-secrets (signer on, trust domain, signer name)
    S->>K: publish ClusterTrustBundle (signer name, CA certificate)
    Admin->>K: helm install provider-aws (Deployment, Service, ClusterRuntimeConfig "aws")
    KL->>K: PodCertificateRequest (pod, namespace, ServiceAccount, public key)
    S->>K: check policy, issue certificate (SPIFFE ID + Service DNS names)
    KL->>P: mount key, certificate and trust bundle; start the pod
    Note over C: same steps for the core: a client certificate with its own SPIFFE ID
    C->>P: TLS handshake
    P-->>C: server certificate
    C->>C: chains to the trust bundle? DNS SAN matches serverName?
    C->>P: client certificate
    P->>P: chains to the trust bundle? read the SPIFFE ID
    Note over KL,S: before expiry the kubelet requests a new certificate,<br/>and both sides hot-reload the files
```

What this needs:

- Kubernetes 1.37 or later. Pod Certificates and Cluster Trust Bundles both
  went GA in 1.37 and are on by default: the `PodCertificateRequest`,
  `ClusterTrustBundle` and `ClusterTrustBundleProjection` feature gates
  default to true, and are locked on from 1.38. No feature gate or
  `--runtime-config` is needed. Older clusters are covered in "Clusters older
  than Kubernetes 1.37".
- The signer must be running for a pod to start: the kubelet does not start a
  pod until all of its certificates are issued. Running pods keep working
  until their certificates expire, so the certificate lifetime is the outage
  budget for the signer.
- The signer does not mount a certificate from itself.

### `External`: certificates the operator issues

`issuer: External` is unchanged from [API.md](./API.md): the runtime config
names the server CA (`caBundle` or `caRef`) and, for mutual TLS, the core's
client certificate (`clientCertificate.secretRef`). The core reads them
through the Kubernetes API and watches them for renewals. This is the path for
cert-manager and corporate PKIs that issue per-runtime-config identities, and
for provider middlewares outside the cluster.

### What the provider middleware checks

The client certificate must chain to the provider middleware's trust bundle.
The SDK then reads the identity it carries: the SPIFFE ID, or the DNS name for
certificates without one. Whether that identity may call is authorization:
the SDK's allowed clients, by default only the ESO core's SPIFFE ID
([AUTHORIZATION.md](./AUTHORIZATION.md)).

With one CA for every workload, "signed by the ESO signer" only means "a pod
the signer approved". The name in the certificate is what identifies the
caller, never the chain alone. The SDK does this for provider authors.

### Rotation and hot reload

This is the biggest advantage of the model: nothing to store and nothing to
rotate. No certificate or key is kept in a Secret, and nobody in ESO renews
anything. The kubelet requests a new certificate at the time the signer gives
(`beginRefreshAt`) and swaps the files atomically. The SDK watches the files
and serves new handshakes with the new certificate without dropping the
listener. The core does the same for its own certificate and trust bundle.
`maxConnectionAge` on the runtime config makes the core re-dial, so new
certificates and new trust bundles take effect on long-lived connections.

## The core by token

With `auth.serviceAccountToken`, the core sends a short-lived ServiceAccount
token on every call, as the bearer token in the call metadata
([PROTOCOL.md](./PROTOCOL.md) "Call metadata"). The token authenticates the
core: it is signed by an issuer the provider middleware trusts, and its
subject is the core's ServiceAccount. Its audience names the runtime config,
which is what authorization uses ([AUTHORIZATION.md](./AUTHORIZATION.md)).

The core asks the TokenRequest API for one token per runtime config, for its
own ServiceAccount, bound to its pod, valid for `--provider-token-expiration`.
It keeps the token until most of its lifetime has passed.

The provider middleware checks, on every call before the operation runs:

| Claim | Means | The provider middleware checks |
| --- | --- | --- |
| signature, `iss` | who signed the token | it is one of its trusted issuers, and the signature verifies with that issuer's public keys |
| `sub` | who is calling | it is an allowed subject for that issuer (by default, the ESO core's ServiceAccount) |
| `exp` | how long the token is valid | it has not expired |

A missing or invalid token is `Unauthenticated`, and the runtime config
reports `AuthenticationFailed`.

A token is never sent over cleartext or to an unverified server. The API
already forbids `auth` without TLS; one more CEL rule (R18 in
[VALIDATION.md](./VALIDATION.md)) forbids `serviceAccountToken` with
`insecureSkipVerify`. A token sent to whatever answers is a token handed to
it. The threat analysis is to be addressed later in the threat model.

### Verifying the token

The provider middleware verifies the token offline, against the cluster's
public keys from ServiceAccount issuer discovery
(`/.well-known/openid-configuration`, `/openid/v1/jwks`; stable since 1.21).
This is what lets a provider middleware outside Kubernetes accept the token:
it is how AWS, GCP and Azure workload identity federation accept Kubernetes
tokens. Two things follow:

- The public keys must be reachable. By default only ServiceAccounts may read
  the discovery endpoints. Managed clusters usually publish a public issuer; a
  self-managed cluster can publish its keys elsewhere with
  `--service-account-jwks-uri`, or the provider middleware can be given a JWKS
  file.
- Each trusted issuer must have its own `iss`, and the SDK refuses two
  trusted issuers with the same one. Managed clusters already get
  per-cluster issuer URLs (EKS and AKS do). kubeadm sets
  `https://kubernetes.default.svc.<dns-domain>`, which is the same on every
  kubeadm cluster, so a provider middleware that trusts several kubeadm
  clusters needs them to set distinct `--service-account-issuer` values, as
  workload identity federation already requires.
- An offline check cannot see that the core's pod was deleted. The short
  lifetime is the revocation. In-cluster provider middlewares can use a
  `TokenReview` instead, which catches tokens of deleted pods.

When both the client certificate and the token identify a workload, the SDK can
also require that they identify the same one (`spiffe://<td>/ns/<ns>/sa/<sa>`
and `system:serviceaccount:<ns>:<sa>`), so a token is useless without the
matching key.

### Can the token authenticate on its own?

Yes. Most HTTP APIs authenticate callers this way, and the "HTTPS +
ServiceAccount token" composition does exactly that: the provider middleware
learns who is calling from `iss` and `sub`, and the server certificate is the
only certificate involved. It is allowed in production, with three
conditions: the core verifies the server (CEL refuses a token with
`insecureSkipVerify` or without TLS), the token is short-lived, and its
audience is exact.

What it costs compared with mTLS + token:

| Risk | Token only | mTLS + token |
| --- | --- | --- |
| A token is copied (a log line, a proxy, a debug dump) | it can be replayed from anywhere until it expires | useless without the client key, when the SDK requires the token and the certificate to name the same workload |
| A token is sent to the wrong server | the TLS check prevents it, as long as the server certificate is verified | the same |
| The owner of a `RuntimeConfig` points it at its own server and collects the token | it can replay the token, but only for calls in that runtime config's namespace: the SDK binds the audience to `RequestContext` ([AUTHORIZATION.md](./AUTHORIZATION.md) "By the token's audience") | it cannot replay it at all without the core's client key |
| Revocation | only by expiry, unless the provider middleware calls `TokenReview` | the same, plus the certificate's own expiry |
| Who can reach the provider middleware at all | anyone on the network; every call is rejected without a token, but the endpoint is open | only holders of a certificate the trust bundle accepts |

So token only is the right choice where client certificates cannot reach (a
provider middleware outside the cluster, behind an ingress that terminates
TLS), and mTLS + token is the default wherever both are available.

## Clusters older than Kubernetes 1.37

Pod Certificates are GA from 1.37 (beta, off by default, in 1.35 and 1.36).
On older clusters the default source of `Managed` certificates is not
available, and the ESO chart refuses it when the cluster does not serve the
`PodCertificateRequest` API, with a message that names the alternatives. The
compositions, the token and the flags stay the same. Only where the
certificates come from changes.

| Option | Runtime config | Certificates come from | Rotation | Fits when |
| --- | --- | --- | --- | --- |
| cert-manager, mounted | `issuer: Managed` | cert-manager Secrets that the charts mount into the core and the provider middleware at install time (`identity.source: Secret`) | cert-manager renews; the kubelet updates the mounted files; both sides hot-reload | one identity for the core is enough, and no Secret should be read through the API |
| cert-manager, referenced | `issuer: External` | `caRef` and `clientCertificate.secretRef`, read through the API | cert-manager renews; the core watches the Secrets | per-runtime-config client identities are wanted |
| SPIRE | `issuer: Managed` | the SPIFFE Workload API, through the spiffe-csi-driver (`identity.source: SPIFFE`) | SPIRE rotates; the SDK and the core read the Workload API | the cluster runs SPIRE |
| Token only | `issuer: External`, `auth: {serviceAccountToken: {}}` | a serving certificate for the provider middleware only, from any CA; no client certificate | whatever issues the serving certificate | none of the above; the token authenticates the caller |

A service mesh is not one of the options yet: it needs an API change
("Extending").

Upgrading the cluster to 1.37 later is a chart change to the pod-certificate
source; no runtime config changes.

## Data model

### Runtime config

The fields are the ones [API.md](./API.md) defines; this document gives
`Managed` and `serviceAccountToken` their meaning.

```go
type RuntimeConfigTLS struct {
	// Enabled: default true for an address, false for a socket.
	Enabled *bool

	// Issuer of the SERVER certificate, and therefore what the core trusts.
	//   Managed   the core's install-time identity and trust bundle: by default
	//             pod certificates from the ESO signer
	//   External  caBundle or caRef, read through the API
	Issuer TLSIssuer

	CABundle           []byte
	CARef              *CARef
	ServerName         string // default: the host part of endpoint.address
	InsecureSkipVerify bool   // development only; CEL: never with a token (R18)
}

type RuntimeConfigAuth struct {
	// The core's client certificate. {} with Managed: the core pod's own
	// certificate. SecretRef with External: a Secret read through the API.
	ClientCertificate *ClientCertificate

	// A short-lived token per runtime config, sent with every call. Its
	// audience is in AUTHORIZATION.md.
	ServiceAccountToken *ServiceAccountTokenAuth
}
```

### ESO chart values

The names below are a proposal; the exact values are decided during
implementation. The signer and the core read the same values, so the defaults
agree on both sides.

These values are set once, on the ESO chart, not per runtime config. The core
is one pod with one identity, and it presents that identity to every provider
middleware whose runtime config says `issuer: Managed`; which runtime config a
call is for travels in the token ([AUTHORIZATION.md](./AUTHORIZATION.md)). A
runtime config that needs a client identity of its own uses `issuer: External`
instead, and `External` runtime configs ignore these values. Each provider
middleware's chart has the same `identity` and `trustBundle` values for its
own server certificate.

```yaml
providerRuntime:
  enabled: true
  trustDomain: external-secrets.local          # SPIFFE IDs
  identity:                                    # the core's own certificate for Managed
    source: PodCertificate                     # PodCertificate | Secret | SPIFFE
    podCertificate:
      signerName: external-secrets.io/provider-identity
      maxExpirationSeconds: 86400
    # secret: {name: eso-core-client-tls}      # source: Secret, mounted as a volume
    # spiffe: {socketPath: /spiffe-workload-api/spire-agent.sock}
  trustBundle:
    source: ClusterTrustBundle                 # ClusterTrustBundle | Secret | ConfigMap, mounted
  signer:
    enabled: true                              # false when another signer serves signerName
    ca: {secretName: ""}                       # empty: generate one
    serverNamespaces: []                       # namespaces whose pods may get server certificates; empty: none
    allowAllServerNamespaces: false            # unhardened: every namespace; prints the chart warning
  allowedIssuers: [Managed, External]          # --provider-allowed-issuers
  allowedAuth: [clientCertificate, serviceAccountToken]   # --provider-allowed-auth
  requireServiceAccountToken: false            # --provider-require-service-account-token
  tokenExpiration: 10m                         # --provider-token-expiration
```

### Provider middleware (SDK)

```go
type AuthenticationConfig struct {
	// Mutual, Server, Plain (development) or Socket. Must match what the
	// runtime config says.
	Mode TransportMode
	// Where the certificate and the trust bundle are mounted; hot-reloaded.
	CredentialsDir string
	// Issuers whose tokens it accepts.
	Issuers []TrustedIssuer
	// Require the token's subject and the client certificate to name the
	// same workload.
	RequireSameWorkload bool
}

type TrustedIssuer struct {
	// The iss claim, for example https://kubernetes.default.svc.cluster.local.
	Issuer string
	// Where the public keys come from: OIDC discovery, a JWKS URL or a JWKS
	// file.
	Keys KeySource
	// Allowed sub claims, for example
	// system:serviceaccount:external-secrets:external-secrets.
	Subjects []string
	// Use TokenReview instead of the offline check (in-cluster only).
	TokenReview bool
}
```

The provider chart renders the defaults: the cluster's issuer and the ESO
core's ServiceAccount as subject.

## Plugging in other tools

| I want to | Then |
| --- | --- |
| Use another pod-certificate signer instead of the ESO signer | Set `signer.enabled: false` and `identity.podCertificate.signerName` to that signer, on the ESO chart and the provider chart. The trust bundle comes from that signer's `ClusterTrustBundle`. Runtime configs keep `issuer: Managed`. |
| Use cert-manager with one identity for the core | Issue the certificates as Secrets (example below), set `identity.source: Secret` and `trustBundle.source: Secret`, and keep `issuer: Managed`. The charts mount the Secrets as volumes, so the kubelet delivers renewals and the core never reads them through the API. |
| Use cert-manager with an identity per runtime config | Use `issuer: External` with `caRef` and `clientCertificate.secretRef`, as API.md describes. |
| Use SPIRE | Set `identity.source: SPIFFE` and mount the Workload API socket (spiffe-csi-driver); keep `issuer: Managed`. |
| Not send a token | Leave `serviceAccountToken` out of `auth`: mTLS only. |
| Run a provider middleware outside Kubernetes | Use "gRPC+TLS + ServiceAccount token": `issuer: External` with the server's CA in `caBundle`, and issuer keys the provider middleware can reach. |
| Use a service mesh, a SPIFFE JWT-SVID or a token file | Not yet: each needs an API change ("Extending"). |

cert-manager with a self-signed CA, for one provider middleware:

```yaml
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: eso-selfsigned}
spec: {selfSigned: {}}
---
apiVersion: cert-manager.io/v1
kind: Certificate                  # the CA, kept in cert-manager's namespace
metadata: {name: eso-provider-ca, namespace: cert-manager}
spec:
  isCA: true
  commonName: eso-provider-ca
  secretName: eso-provider-ca
  duration: 87600h                 # 10 years; cert-manager's default is 90 days
  privateKey:
    algorithm: ECDSA
    size: 256
    rotationPolicy: Never          # keep the CA key across renewals (see below)
  issuerRef: {name: eso-selfsigned, kind: ClusterIssuer}
---
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: eso-provider-ca}
spec: {ca: {secretName: eso-provider-ca}}
---
apiVersion: cert-manager.io/v1
kind: Certificate                  # server certificate, provider namespace
metadata: {name: provider-aws-server, namespace: provider-aws}
spec:
  secretName: provider-aws-server-tls
  dnsNames: [provider-aws.provider-aws.svc]
  usages: [server auth]
  issuerRef: {name: eso-provider-ca, kind: ClusterIssuer}
---
apiVersion: cert-manager.io/v1
kind: Certificate                  # client certificate, ESO namespace
metadata: {name: eso-core-client, namespace: external-secrets}
spec:
  secretName: eso-core-client-tls
  uris: [spiffe://external-secrets.local/ns/external-secrets/sa/external-secrets]
  usages: [client auth]
  issuerRef: {name: eso-provider-ca, kind: ClusterIssuer}
```

cert-manager's CA issuer also writes `ca.crt` into each Secret, so the same
Secret carries the core's certificate and the trust bundle. There are two ways
to use it, after a word on the CA itself.

**Renewing the CA.** cert-manager renews the CA certificate on its own
schedule and, since 1.18, generates a new key by default when it does. The
leaf certificates renew separately, and each leaf Secret's `ca.crt` is the CA
that signed that leaf. After a CA key change, one side would present a
certificate from the new CA while the other still trusts only the old one, and
the handshake would fail. `rotationPolicy: Never` keeps the CA key across
renewals, so leaves signed before and after a renewal chain to the same key.
To change the CA key on purpose, publish both CAs first, for example with
trust-manager into a ConfigMap mounted as `trustBundle.source: ConfigMap`, or
in `caBundle` for `External`; let every leaf renew from the new CA; then drop
the old one. The ESO signer does the same staged rollover with its
`ClusterTrustBundle`.

**Mounted, with `issuer: Managed`: one identity for the core.** The ESO chart
mounts the Secret into the core pod at install time, once, and the core
presents it to every `Managed` runtime config. The kubelet delivers renewals,
and the core never reads the Secret through the API. The provider chart does
the same with `provider-aws-server-tls`.

```yaml
# ESO chart values
providerRuntime:
  identity:
    source: Secret
    secret: {name: eso-core-client-tls}     # tls.crt, tls.key
  trustBundle:
    source: Secret
    secret: {name: eso-core-client-tls, key: ca.crt}
```

```yaml
# runtime config: nothing beyond the defaults and the token
spec:
  endpoint: {address: provider-aws.provider-aws.svc:8443}
  auth:
    clientCertificate: {}
    serviceAccountToken: {}
```

**Referenced, with `issuer: External`: an identity per runtime config.** Each
runtime config names its own client certificate and CA, and the core reads
them through the API and watches them for renewals. No ESO chart values are
involved.

```yaml
spec:
  endpoint: {address: provider-aws.provider-aws.svc:8443}
  tls:
    enabled: true
    issuer: External
    caRef: {kind: Secret, name: eso-core-client-tls, namespace: external-secrets, key: ca.crt}
  auth:
    clientCertificate:
      secretRef: {name: eso-core-client-tls, namespace: external-secrets}
    serviceAccountToken: {}
```

## Extending

A new way to authenticate is a new `tls` or `auth` member, so it is **an API
change** to the runtime config, made the way [PROTOCOL.md](./PROTOCOL.md)
"Extending the contract" describes: the field is reserved first and refused
with `ProtocolNotSupported` until the core implements it, and it stays off
until the administrator allows it in the controller flags. None of these is
part of this design yet. Their authorization side is in
[AUTHORIZATION.md](./AUTHORIZATION.md) "Extending".

### Service mesh

The mesh encrypts the hop and authenticates both pods with its own
certificates; the core speaks plaintext to its own sidecar.

- **API change.** A new value, for example `tls.issuer: Mesh` with
  `tls.enabled: false`. Today `enabled: false` on an address is a development
  composition, flagged and `Insecure=True`; `Mesh` would be a production
  composition, shown in `status.transport` and not flagged, because it is a
  declaration by whoever creates the runtime config.
- **What the provider middleware sees.** Plaintext without the caller's
  certificate. It authenticates the core by the token, or relies on the
  mesh's own authentication and authorization policy.
- **Risk.** A runtime config that declares `Mesh` where there is no mesh, or
  no strict mutual TLS, sends plaintext. The administrator can refuse `Mesh`
  with `--provider-allowed-issuers`.

### SPIFFE JWT-SVID and token files

- **API change.** New members under `auth` next to `serviceAccountToken`, for
  example `auth.spiffe: {audience}` (a JWT-SVID from the SPIFFE Workload API,
  which takes the audience per call) and `auth.tokenFile: {path}` (a file in
  the core pod kept fresh by another tool, such as a Vault agent).
- **`tokenFile` on `ClusterRuntimeConfig` only**, for the same reason as IPC:
  the path names something inside the core's pod. A tenant that could name a
  path could make the core read another runtime config's token and send it to
  the tenant's own endpoint, where it can be replayed. A flag that allowed it
  on namespaced runtime configs would allow exactly that, so there would be
  none.
- **SDK.** A trusted issuer whose keys come from the SPIFFE JWT bundle, or
  from whatever issuer the file's tool uses.

### IETF WIMSE

The WIMSE drafts pair a Workload Identity Token, which binds a public key to a
workload, with a Workload Proof Token the workload signs for each request.
That removes bearer-token replay: a copied token is useless without the key.

- **API change.** A new member under `auth`, for example `auth.wimse: {}`.
- **Core.** It gets a Workload Identity Token from an identity server (SPIRE
  has experimental support), and signs a proof token for every call with the
  key the identity token binds.
- **Contract.** The call carries two entries instead of the bearer token: the
  identity token and the proof token. Call metadata is a closed set
  ([PROTOCOL.md](./PROTOCOL.md) P11), so this adds entries and a binding rule
  for each, without changing any message.
- **SDK.** A verifier that checks the identity token against a trusted
  issuer, then the proof token's signature, audience, time and request
  binding.
- **Status.** The drafts are not RFCs yet. A SPIFFE ID is a valid WIMSE
  identifier, so the audience and subject rules carry over unchanged.

## RBAC

- **ESO signer:** `sign` on `signers` for its signer name; `get`, `list`,
  `watch` on `podcertificaterequests` and `update` on their `/status`;
  `attest` on `signers` and `create`/`update` on `clustertrustbundles` for its
  signer name; `get` on `pods` and `list` on `services` to check DNS names; the
  Secret holding its CA, in the ESO namespace. It writes no Secret outside the
  ESO namespace.
- **ESO core:** `create` on `serviceaccounts/token` for its own ServiceAccount
  only (`resourceNames`). With `Managed` it reads no Secret for its own
  identity: certificates and trust bundles are mounted. With `External`, it
  reads the referenced Secrets and ConfigMaps with the access it already has.
- **Provider middleware:** nothing for certificates, because the kubelet
  mounts them. `create` on `tokenreviews` only if it uses `TokenReview`; that
  is the token-review group in [VALIDATION.md](./VALIDATION.md) "Provider
  access to the Kubernetes API".

## Monitoring

```
# ESO signer
eso_signer_certificates_issued_total{kind}           # kind: client | server
eso_signer_requests_denied_total{reason}

# ESO core
eso_provider_token_requests_total{runtime_config}
eso_provider_token_request_failures_total{runtime_config}
eso_provider_certificate_expiry_seconds{kind}         # its own certificate and trust bundle

# Provider middleware (SDK)
provider_certificate_hot_reload_total
provider_certificate_hot_reload_failures_total
provider_token_rejections_total{reason}               # reason: expired | issuer | subject | signature
```

Recommended alerts: a certificate within a quarter of its lifetime of expiry, a
signer denial, a hot-reload failure, and token rejections from a known caller.

## Design decisions

### AU1. Pod certificates instead of cert-controller Secrets

- **Why:** Pod certificates are the interface Kubernetes guarantees that
  keeps certificate rotation automatic and keys in memory only, mounted by the
  kubelet. Keys never leave the node and never sit in etcd; the kubelet
  authenticates every request, so there is no bootstrap problem; the signer
  writes no Secret outside the ESO namespace.
- **Cost:** Kubernetes 1.37 or later for the default source; the signer is a
  startup dependency for every pod that mounts a certificate; one CA for every
  workload, so names must be checked, not just chains. Pod certificates are
  per pod, so the core presents one certificate to every provider middleware;
  which runtime config a call is for travels in the token
  ([AUTHORIZATION.md](./AUTHORIZATION.md) AZ1).
- **Rejected, keep cert-controller behind `Managed`** (the previous revision
  of this design): one CA and one client certificate per runtime config, at
  the cost of three Secrets per runtime config, keys at rest in etcd, a Secret
  write into every provider namespace, and an identity that only works
  in-cluster. It duplicates what the kubelet now does.
- **Rejected, per-runtime-config certificates requested by the core through
  the CSR API:** it works, but the core would re-implement approval and
  rotation, and it only covers the ESO signer.

### AU2. Offline token verification by default

- **Why:** it is the only check that also works outside Kubernetes, and it
  needs no RBAC. It is how cloud workload identity federation already accepts
  Kubernetes tokens.
- **Cost:** no revocation beyond the token's lifetime, so lifetimes are
  minutes. `TokenReview` stays available in-cluster.

### AU3. Keep the approved API

The runtime config fields stay as [API.md](./API.md) defines them. This
design changes who issues `Managed` certificates and implements the reserved
`auth.serviceAccountToken`. Together with [AUTHORIZATION.md](./AUTHORIZATION.md),
it adds three CEL rules (R18–R20) and one condition reason
(`AuthMethodNotAllowed`). Anything else new, such as a service mesh or other
token sources, waits for an API change of its own.

### AU4. `Managed` identity is install time

With `Managed`, the core's certificate and trust bundle are files mounted at
install time: a pod certificate, a mounted Secret or ConfigMap, or the SPIFFE
Workload API. The core never reads them through the Secrets API, and nothing
in the runtime config points at them. `External` keeps the per-runtime-config
references API.md defines.

- **Why:** the kubelet then delivers every renewal, the core needs no Secret
  access for its own identity, and a tenant cannot name a credential for the
  core to present.
- **Cost:** a change of the `Managed` identity source is a chart upgrade and a
  restart of the core.

### AU5. Every mechanism is pluggable, and the administrator bounds it

Each runtime config picks its composition, within what the controller flags
allow. Compositions without client authentication on a network endpoint, or
without server verification, need
`--experimental-allow-insecure-provider-transport` and set `Insecure=True`.

### AU6. The runtime config object is the registration

A provider middleware is known to ESO when a `RuntimeConfig` or
`ClusterRuntimeConfig` points at it. The object is RBAC-gated, carries the
address, transport and token settings, and needs no restart to add. Label
discovery and static controller flags, which the proofs of concept used, are
rejected ([API.md](./API.md)).

### AU7. Hot reload is mandatory

Certificates rotate daily by default, so provider middlewares and the core
reload them in place. It is implemented once, in the SDK.
