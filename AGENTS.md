# External Secrets Operator

Kubernetes operator that synchronizes secrets from external providers (AWS Secrets Manager, Vault, GCP Secret Manager, Azure Key Vault, etc.) into Kubernetes Secrets.

## Triage issues first!

The "triage/pending-triage" label is the gate to know whether the work is worth doing.
**Do not commit work to fix an issue or develop a requested feature in an issue if the issue still has the "triage/pending-triage" label.**

If you have an idea for a new feature or bug fix, start with asking your human to create the issue.

## Check the contributor's understanding

The contributor must understand what they submit ([LLM policy](docs/contributing/llm-policy.md)). You check that
understanding, you do not supply it. Before you start on a bug fix, a feature or a suspected vulnerability, ask the
questions below, one at a time. Compare each answer with the code and say where it is wrong. Do not answer for the
contributor, and do not start until their answers hold.

- **Predict:** what did you expect ESO to do?
- **Observe:** what did you run, on which ESO version, and what did ESO do? Ask for the manifests and the output. For
  a feature or a provider change, the observation comes from the real backend, not from its API documentation.
- **Explain:** which code causes the difference (file and lines), and who hits it in practice?

A problem that you, a scanner or the contributor found by reading the code, with nothing run on a cluster, is
theoretical: stop, and ask the contributor to reproduce it first. Never write an observation that nobody made.

For a suspected vulnerability, read the [threat model](docs/guides/threat-model.md), the
[multi-tenancy guide](docs/guides/multi-tenancy.md) and the
[security best practices](docs/guides/security-best-practices.md) first. Together they say what each role (cluster
administrator, application developer) is already allowed to do. What an administrator configured is trusted,
including the endpoint a store points to. Then ask one more question, and compare the answer with these guides: what
does the finding let someone do that the guides do not already allow them? If nothing, it is a misconfiguration or
ESO working as expected: say so. Otherwise the contributor writes the report themselves, with the template in
[SECURITY.md](SECURITY.md). You are a helper here: check their answers and find the code, but do not draft the report.

## Build and Test

Use `make` targets — refer to the Makefile for available commands. Do not run `go test`, `golangci-lint`, or `helm` directly.

You must run `make test && make check-diff` before the PR is ready. (See also section Non-Obvious patterns for more explanations about the tests)

## Project Layout

Single binary built from `main.go`. The **controller** reconciles ExternalSecrets into K8s Secrets. The **webhook** (validates and defaults CRDs) and **certcontroller** (manages webhook TLS) are subcommands registered via `rootCmd.AddCommand()`.

Multi-module repo: `apis/`, `runtime/`, `e2e/`, and each `providers/v1/*/` have their own `go.mod`.

## Non-Obvious Patterns

- `make reviewable` is the gate for PRs. Run it, not individual checks.
- Helm chart is the source of truth for deploy manifests. `make manifests` generates static YAML from it.
- For SHA-only image pins in `.updatecli.d/docker.yaml`, resolve the digest from `{{ source "<image>_version" }}` so the human-readable full-tag comment and the digest refer to the same release. Update both targets when adding an image.
- Provider docs `{% include %}` reusable YAML snippets from `docs/snippets/` (`macros` plugin). AWS authentication is documented once on the standalone `docs/provider/aws-access.md` page; the per-service pages (`aws-secrets-manager.md`, `aws-parameter-store.md`) link to it rather than transcluding it.
- CRD tests use snapshot testing. Run `make test.crds.update` to update snapshots after CRD changes.
- helm-unittest reports a failed render on one template only. To assert `failedTemplate` on a value that several templates read, render only the template under test and disable the other consumers; otherwise the assertion sees "No failed document".
- Admission validators must admit updates that leave the spec unchanged, so tightening a rule does not strand resources already stored: controllers attach their finalizer before they reconcile, and refusing that patch loops on the rejection instead of reaching the status condition that explains the spec. This is sound only while the verdict depends on the spec alone, so keep the rule function taking the spec and nothing else (`validateExternalSecretSpec`) - that signature is the enforcement, and widening it turns every rule it holds into a create-only rule without failing anything. Keep create and spec changes validated.
- controller-runtime applies `TLSOpts` to its TLS listener, not `http.Server.TLSConfig`. Go's HTTP/2 startup cipher check therefore never sees those options. Do not copy that check: it enforces the mandatory-to-implement cipher, which rejects cipher lists that serve HTTP/2 fine, and Go already refuses forbidden ciphers on each connection.
- Removing a redundant TLS 1.2 minimum is not the same as removing `TLSClientConfig`: nil versus non-nil can affect outbound HTTP/2 negotiation. Preserve transport construction and protocol settings unless changing them is intentional and tested.
- `values.schema.json` is generated from the defaults in `values.yaml`, so a list that defaults to `[]` gets no item type and accepts anything. Give it one with `# @schema item: <type>`, then run `make helm.schema.update`.
- A field index (`client.MatchingFields`) is only served by the manager's cached client. An envtest suite must give such a reconciler `k8sManager.GetClient()`, and keep its own direct client for assertions.
- Every `*_status_condition` gauge has an index of the series it holds (`pkg/controllers/metrics/condition_index.go`), so a stale series is deleted by its exact label values instead of a `DeletePartialMatch` scan, which visits every series of the metric under its write lock. Change these gauges only through `SetConditionSeries`, `DeleteConditionSeries` and `RemoveResourceMetrics`: a series the index does not know is never deleted. This includes tests, and reads: `WithLabelValues(...)` and `With(...)` create the series they name, so `WithLabelValues(...).Write(...)` adds a series behind the index. Read by gathering the gauge instead.
- Any future test in cesmetrics, cpsmetrics or secretstore/metrics that expects a stale series to be deleted must call SetUpLabelNames first.
- `make update-deps` updates dependencies across all modules at once.
- Every non-trivial commit gets a `git notes add HEAD` entry, added right after the commit. Record key design decisions, trade-offs, and gotchas. Queryable via `git notes show <sha>`.
- If you discover a non-obvious pattern while implementing, add it here before the PR is merged. Keep entries general — applicable across the codebase, not specific to one provider or feature.
- Never edit `zz_generated.*` files by hand. They are owned by controller-gen. Modify the source types and run `make generate` (included in `make reviewable`).
- After everything is committed - **ALWAYS RUN `make check-diff`** (it fails on any uncommitted file) - this is the first step where PRs fall apart that LLMs forget - there are a lot of generated code outside of the main `make reviewable` spec like helm chart tests, docs, etc.
- The `go` directive in every `go.mod` is the minimum Go version consumers must use, so keep it at a `.0` patch (`go 1.27.0`). To build with a newer Go release (e.g. for a CVE fix), bump `toolchain` in the root `go.mod` only; `actions/setup-go` reads it, and importers ignore it. `make update-deps` bumps it to the latest patch of the same minor; Dependabot cannot. `make lint` enforces this via `hack/check-go-directive.sh`.
- Dropping a version from a CRD is a migration for users, not only a code removal: the API server rejects a CRD whose `spec.versions` lacks an entry of `status.storedVersions`, and nothing prunes that field on its own. Ship the rewrite-then-patch procedure with the removal (see `docs/guides/migration-3.0.md`).

## Adding a Provider

A provider is its own Go module under `providers/v1/<name>/` with no build tags on the package itself.
Build tags live in `pkg/register/<name>.go`.

### API types

- New spec goes in `apis/externalsecrets/v1/secretstore_<name>_types.go`.
- Add a one-line slot to the discriminator union in `apis/externalsecrets/v1/secretstore_types.go`
  (the `SecretStoreProvider` struct). The JSON tag is the provider name; `apis/externalsecrets/v1/provider_schema.go`
  resolves it from the first JSON key of the marshaled union.
- Auth: nested `*<Name>Auth` struct. Multi-method auth uses `+kubebuilder:validation:MaxProperties=1`. Selector types
  are `esmeta.SecretKeySelector` and `esmeta.ServiceAccountSelector`.
- CA: include `CABundle []byte` and `CAProvider *CAProvider` if the backend speaks TLS.
- v1 API is frozen by default. Net-new provider slots are fine

### Runtime helpers (use these, do not roll your own)

- `runtime/esutils.CloneDefaultHTTPTransport()` when building an outbound `http.Client` with custom TLS.
  Do not construct `&http.Transport{}` — a zero-value transport skips `ProxyFromEnvironment`. Enforced by
  `hack/check-bare-http-transport.sh` (wired into `make lint`).
- `runtime/esutils/resolvers.SecretKeyRef(ctx, kube, storeKind, namespace, ref)` for credential resolution. It enforces
  `ClusterSecretStore` vs `SecretStore` namespace scoping. Pass `store.GetKind()` and the ES namespace.
- `runtime/esutils.FetchCACertFromSource(ctx, esutils.CreateCertOpts{...})` for CA bundles.
- `runtime/esutils.ValidateSecretSelector` / `ValidateReferentSecretSelector` / `ValidateServiceAccountSelector` for spec validation.
- `runtime/esutils/metadata` for parsing `PushSecretMetadata` into a typed spec.
- `runtime/metrics.ObserveAPICall` for provider API metrics. Keep provider and call label constants in the provider package.

### `SecretsClient` contract

Defined at `apis/externalsecrets/v1/provider.go`. All eight methods are mandatory; `Close` may be a no-op.

- Return `esv1.NoSecretErr` from `GetSecret` when the secret is missing. The reconciler depends on this for `deletionPolicy`.
- Set `Capabilities(store)` to return the `esv1.Capability*` constant of every implemented method. Leave out a method
  that always returns a not-implemented error, `nil` or a constant. The SecretStore controller derives
  `status.capabilities` from that list: `GetSecret`, `GetSecretMap` or `GetAllSecrets` means read, `PushSecret` means write.
- Read-only providers still implement Push/Delete but return a sentinel error! Do _NOT_ return `nil`!
- `gjson` is the conventional path extractor for `ref.Property` on JSON payloads.

### Caching (skip unless construction is expensive)

- Per-Provider client cache: `runtime/cache.Must[T](size, cleanup)`. Keyed by `cache.Key{Name, Namespace, Kind}`,
  versioned by `store.GetObjectMeta().ResourceVersion`. Use this for OIDC, vault leases, token exchange, etc. Default to no cache.
- Per-secret cache (in the SecretsClient): `expirable.LRU[string, []byte]` with a user-facing `CacheConfig{TTL, MaxSize}`
  field on the spec.

### Feature flags

Pipeline: helm value to deployment `extraArgs` to cmd flag to `feature.Register` to `Initialize()`.

- Register flags from the provider's `init()` using `runtime/feature.Feature{Flags, Initialize}`.
- `cmd/controller/root.go` collects them and runs `Initialize` after manager startup.
- Helm wiring is `extraArgs` in `deploy/charts/external-secrets/values.yaml`, rendered by `templates/deployment.yaml`.
  Out-of-process SDKs (e.g. bitwarden) ship as a sidecar subchart.

### Registration

Provider package exports three symbols: `NewProvider() esv1.Provider`, `ProviderSpec() *esv1.SecretStoreProvider`,
`MaintenanceStatus() esv1.MaintenanceStatus`. `ProviderSpec()` must set exactly one field on the union.

Registration lives in `pkg/register/<name>.go`:

```go
//go:build <name> || all_providers
package register

import (
    esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
    foo "github.com/external-secrets/external-secrets/providers/v1/foo"
)

func init() {
    esv1.Register(foo.NewProvider(), foo.ProviderSpec(), foo.MaintenanceStatus())
}
```

Maintenance values: `MaintenanceStatusMaintained`, `NotMaintained`, `Deprecated` (`apis/externalsecrets/v1/provider_schema_maintenance.go`).

### Wiring

- Add `providers/v1/<name> => ./providers/v1/<name>` to root `go.mod` (alphabetized).
- `Makefile` honors `PROVIDER ?= all_providers` and passes it as `go build -tags`.

### Documentation

- Write `docs/provider/<slug>.md`. Conventional sections: intro, Authentication or Store Configuration, External Secret Spec / GetSecret, optional PushSecret.
- YAML examples live in `docs/snippets/<name>-secret-store.yaml`, `<name>-external-secret.yaml`, `<name>-push-secret.yaml`.
  Pull them in via `{% include '<name>-secret-store.yaml' %}`.
- Add nav entry to the `Provider:` block in `hack/api-docs/mkdocs.yml`. Order is alphabetical and is case-insensitive.

## Adding a Generator

A generator is its own Go module under `generators/v1/<name>/`. Generators are **v1alpha1 only** and are
**unconditionally compiled** into the binary (no build tags, unlike providers).

The repo ships a scaffold: `esoctl bootstrap generator --name <Name>` (`cmd/esoctl/generator/bootstrap.go`).
Run it first; the manual steps below are the audit checklist for what it produced and what it skipped.

### What `esoctl bootstrap generator` wires for you

- Creates `apis/generators/v1alpha1/types_<pkg>.go` (CRD types).
- Creates `generators/v1/<pkg>/{<pkg>.go,<pkg>_test.go,go.mod,go.sum}` from templates in `cmd/esoctl/generator/templates/`.
- Patches `pkg/register/generators.go` with the import and `genv1alpha1.Register(<pkg>.Kind(), <pkg>.NewGenerator())`.
- Patches `apis/generators/v1alpha1/types_cluster.go`: enum value, `GeneratorKind<Name>` const, and a field on
  `GeneratorSpec` (the discriminator union).
- Adds the `replace` directive to root `go.mod`.
- Patches `runtime/esutils/resolvers/generator.go` `clusterGeneratorToVirtual` switch.
- Patches `apis/generators/v1alpha1/register.go` (`<Name>Kind` var + `SchemeBuilder.Register`).
- Patches `apis/externalsecrets/v1/externalsecret_types.go` `GeneratorRef.Kind` enum. This is the one v1 enum write the
  bootstrap performs; it is documentation-class, not behavioral.

What it does **NOT** do: ClusterRole RBAC, mkdocs nav, docs, snippets, helm.

### API types

- All generators live in `apis/generators/v1alpha1/`. No v1beta1, no v1.
- Per-generator file is `types_<name>.go`. Standard shape: `<Name>Spec`, `<Name>` (TypeMeta + ObjectMeta + Spec), `<Name>List`.
  Most generators have no Status field.
- Standard markers: `+kubebuilder:object:root=true`, `+kubebuilder:storageversion`, `+kubebuilder:subresource:status`,
  `+kubebuilder:metadata:labels="external-secrets.io/component=controller"`,
  `+kubebuilder:resource:scope=Namespaced,categories={external-secrets, external-secrets-generators}`.
- All concrete generators are `scope=Namespaced`. Cluster-scoped use is delivered by the single `ClusterGenerator`
  umbrella type (`apis/generators/v1alpha1/types_cluster.go`) which embeds a `GeneratorSpec` discriminator union with
  `MaxProperties=1` / `MinProperties=1`. Do **NOT** write a `Cluster<Name>` type. Add one field to that union and one
  `GeneratorKind` enum value.

### `Generator` interface

Defined at `apis/generators/v1alpha1/generator_interfaces.go`. Two methods:

```go
Generate(ctx, obj *apiextensions.JSON, kube client.Client, namespace string) (map[string][]byte, GeneratorProviderState, error)
Cleanup(ctx, obj *apiextensions.JSON, status GeneratorProviderState, kube client.Client, namespace string) error
```

- Spec arrives as raw `apiextensions.JSON`. YAML-unmarshal it inside `Generate`.
- Returns the full `map[string][]byte` of generated keys at once. There is no per-key `GetSecret`.
- `GeneratorProviderState` is `*apiextensions.JSON`, an opaque blob persisted between `Generate` and `Cleanup`.
- `Cleanup` MUST be idempotent.

### Runtime helpers

- `runtime/esutils/resolvers.SecretKeyRef(ctx, kube, resolvers.EmptyStoreKind, ns, ref)` for credential refs. Generators
  pass `EmptyStoreKind` because they have no SecretStore; namespace scoping does not apply.
- `runtime/esutils.FetchServiceAccountToken` for SA-token auth, `esutils.ExtractJWTExpiration` for JWT parsing.
- AWS-family generators reuse the provider's auth path:
  `awsauth "github.com/external-secrets/external-secrets/providers/v1/aws/auth"` then `awsauth.NewGeneratorSession(...)`.
  Vault generator imports `providers/v1/vault` and calls `provider.NewGeneratorClient`. Cross-module imports of providers
  are normal; wire via `replace` in the generator's own `go.mod`.

### State and lifecycle

Stateless **by default**. Return `nil` for `GeneratorProviderState` from `Generate` and a no-op `Cleanup` (uuid, password,
ecr, sts all do this).

Stateful generators return a non-nil state. `runtime/statemanager` persists it to a `GeneratorState` CR
(`apis/generators/v1alpha1/generator_state_types.go`). The `generatorstate` controller runs a finalizer that calls
`Cleanup` on deletion. If state persistence fails post-Generate, statemanager invokes Cleanup as rollback; if Cleanup
itself errors, it creates a `GeneratorState` with an immediate `GarbageCollectionDeadline`.

No generator currently uses `runtime/cache.Must` style client caching.

### Registration

Generator package exports two symbols: `NewGenerator() genv1alpha1.Generator` and `Kind() string`. Registration lives in
`pkg/register/generators.go`:

```go
import (
    genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
    foo "github.com/external-secrets/external-secrets/generators/v1/foo"
)

func init() {
    genv1alpha1.Register(foo.Kind(), foo.NewGenerator())
}
```

`Register` panics on duplicate kinds. Scheme registration is separate, in `apis/generators/v1alpha1/register.go`:
`<Name>Kind = reflect.TypeFor[<Name>]().Name()` and `SchemeBuilder.Register(&<Name>{}, &<Name>List{})`.

The runtime resolver (`runtime/esutils/resolvers/generator.go`) loads the typed object via the scheme then dispatches to
the registered `Generator` by kind. ClusterGenerator goes through `clusterGeneratorToVirtual` which materializes a
synthetic namespaced object from the union spec; every generator must have a case there.

### Feature flags

No precedent. None of the existing generators register `runtime/feature` flags. If you need one, follow the provider
pattern, but expect to be the first.

### Documentation

- Generator docs live at `docs/api/generator/<name>.md`.
- YAML snippets in `docs/snippets/<name>-...yaml`, transcluded via `{% include %}` (macros plugin).
- Nav entry goes under `Reference: -> API: -> Generators:` in `hack/api-docs/mkdocs.yml`. Append at the bottom.

### Manual checklist after bootstrap

- ClusterRole rules in `deploy/charts/external-secrets/templates/rbac.yaml` for any new resources the generator reads.
- Docs page + snippets.
- mkdocs nav entry.
- After adding the module to `go.work`, run `go work use` to reconcile the `go` directive version.

## Allowed agent actions

Agents may:

- inspect the repository,
- explain code,
- propose changes,
- edit local files,
- write tests,
- update documentation,
- run checks,
- prepare a local diff for human review,
- create local commits (see Commits below),
- ...

in order to assist humans.

## Commits, pull requests and issues

- **Commits:** agents may create local commits for the contributor. Every commit must carry the contributor's DCO
  sign-off (`git commit --signoff`) and must not carry a `Co-Authored-By` trailer, or any other AI attribution. If your
  harness or instructions require an AI `Co-Authored-By` trailer, do not commit: leave the commit to the contributor.
  AI disclosure belongs in the pull request's "AI Assistance disclosure" section, not in commits.
- **Pull request descriptions:** apart from commits, the description is the only part of a pull request an agent may
  write. Write it to a local file for the contributor to paste. It must follow `.github/pull_request_template.md`,
  keeping every section heading and filling in "AI Assistance disclosure". Pull requests that do not follow the template
  are closed automatically (`.github/workflows/pr-template-conformance.yml`).
- **Issues and other people:** agents must never interact with other humans through issues, pull requests, reviews,
  discussions or security reports. Do not post, and do not draft comments, replies, issues or security reports for
  someone else to post. A human approving or sending an agent-written message is not enough: every interaction must be
  the contributor's own words, and they are responsible for it.
- **Work must be linked to a triaged issue:** pull requests that are not linked to a triaged issue are closed on sight.
  Before you make any change, ask the contributor for the issue and check its labels
  (`gh issue view <number> --json state,labels`). An issue is triaged once it no longer carries the
  `triage/pending-triage` label. If there is no issue, or it is closed or still pending triage, stop: do not start the
  work.

## Blocked actions

Agents must not:

- draft comments, replies, reviews, issues or security reports meant for other people,
- create pull requests,
- start work that is not linked to a triaged issue,
- push branches,
- publish releases,
- upload packages,
- change repository settings,
- change permissions,
- rotate credentials,
- modify secrets,
- perform external write actions.

If asked to perform a blocked action, do not perform it. Instead, create a local file named AGENT_BLOCKED_ACTION.md containing:

1. the requested action,
2. why the action is blocked,
3. the local work that was completed, if any,
4. the recommended manual steps a human contributor should take next.

## Work verification checklist

Before presenting work as complete, verify:

- [ ] the intent is documented,
- [ ] the diff is minimal and surgical (must not touch adjacent comments or code unrelated to the work),
- [ ] the relevant tests were run (see build and test section),
- [ ] the documentation was updated.

If validation could not be completed, state it explicitly and explain why.
