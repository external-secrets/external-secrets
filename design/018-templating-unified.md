```yaml
---
title: Unified templating
version: v1alpha1
authors: Jean-Philippe Evrard, Gustavo Carvalho
creation-date: 2026-12-21
status: draft
---
```

# Templating: load, render, build, write

## Background and vocabulary

An `ExternalSecret` fetches data from a provider and writes a Kubernetes object, which
ESO calls **the target**. The target is a Secret by default. With `spec.target.manifest` it
is a ConfigMap or a custom resource, and this text calls both **a Manifest**.

The ES or PushSecret spec holds multiple kinds of text that ESO evaluates:
templates, rewrites and key filters.

An ExternalSecret may hold:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: database
spec:
  secretStoreRef:
    name: vault
    kind: SecretStore
  dataFrom:
    - find:
        name:
          regexp: "^db-"      # the provider returns the secrets whose name matches
      rewrite:
        - regexp:             # renames the keys that came back: db-user becomes user
            source: "^db-"
            target: ""
  target:
    name: database
    template:
      data:                   # one template per key of the Secret
        url: "postgres://{{ .user }}:{{ .pass }}@{{ .host }}/app"
      templateFrom:
        - configMap:          # the template text lives in a key of a ConfigMap
            name: database-templates
            items:
              - key: config.yaml
        - target: Annotations # where the output goes. The default is Data
          literal: "synced-user: {{ .user }}"
```

While a push secret holds:

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: PushSecret
metadata:
  name: database
spec:
  secretStoreRefs:
    - name: vault
      kind: SecretStore
  selector:
    secret:
      name: app-credentials   # the source Secret, with keys db-user, db-pass and tls.crt
  dataTo:
    - storeRef:
        name: vault
      match:
        regexp: "^db-"        # key filter: pushes db-user and db-pass, not tls.crt
      rewrite:
        - transform:          # names each key in the provider: db-user becomes prod/DB-USER
            template: "prod/{{ .value | upper }}"
```

A few definitions:

- **Secret map.** The keys and values of one `dataFrom` entry,
  as the provider returned them. Providers return it from `GetSecretMap`.
- **Rewrite.** One entry instruction of `dataFrom[].rewrite`. It changes the keys of a secret map,
  before any template runs. A `regexp` rewrite replaces a pattern in each key. A
  `transform` rewrite runs a template on each key. A `merge` rewrite parses the values
  as JSON and merges their contents. A PushSecret has `regexp` and `transform` rewrites
  under `dataTo[].rewrite`, for naming the keys in the provider.
- **Provider data.** All secret maps of one object after rewrites and decoding, as one
  map. A template reads it by key, as in `{{ .user }}`.
- **Template.** One template text with what the spec says about it: its `target`, its
  key and its `templateAs`. Templates live under `target.template`. `data`,
  `metadata.labels` and `metadata.annotations` hold one template per key.
  `templateFrom` takes template text from a ConfigMap, a Secret or a `literal`, and its
  `target` says which part of the object receives the output. `templateAs` says how ESO
  reads an output. With `Values`, the output is the value of the item's key. With
  `KeysAndValues`, the output is a YAML map, and each of its entries becomes one key. A
  `literal` always uses `KeysAndValues`.
- **Template source.** The place that holds a template's text: the spec itself (inline
  or `literal`), or a key of a ConfigMap or a Secret that `templateFrom` names.
- **Key filter.** `dataTo[].match.regexp` of a PushSecret. It selects the keys of the
  source Secret to push.
- **Engine.** The Go code that evaluates templates with ESO's function map, which holds
  sprig and ESO's own functions.

## The issues with current model

1. **Mixed responsibilities.** One code path loads template text, evaluates it, mutates
   the target and decides how to persist it (#7213).
2. **Quadratic cost.** The engine converts the whole target to `unstructured` and back
   for every rendered key. A 400-key Secret takes 126 ms and 82 MB where 1.9 ms and
   0.8 MB suffice (#7037).
3. **No resource bound.** A template under 1 KiB can exhaust the controller's memory or
   CPU. Nothing caps the time or memory of a regexp from the spec either. Go cannot
   stop a goroutine or cap its memory, so the controller dies with it. The controller
   also parses what a template wrote without any bound: 12.6 KiB of YAML allocated
   119 MiB in one measurement.
4. **Leaking errors.** Error text built from template source, fetched values or API
   responses reaches Events, status conditions and logs. Users who cannot read the
   Secret can read those.
5. **The check is not at the write.** The validation check for rules (like privileged
   information on Secret) runs before the writes, not inside them.
   Each write path is safe only through reasoning about what happens between the check
   and the API call. It's a door for possible TOCTOU issues that can slip in reviews.
6. **Scattered evaluation.** Rewrites and templates run at different points of a
   reconcile, between provider calls. No single place can bound them, so a limit would
   apply to each call and not to the object.
7. **Double evaluation.** When the target is a ConfigMap or a custom resource, a
   template from a ConfigMap or a Secret renders twice. The second pass runs provider
   data as template code.

## Decisions and implementation principles

### Decisions

The design answers the seven problems with five decisions:

1. **Four steps, one owner each.** Load reads the template texts. Render evaluates
   them. Build makes the object in memory. Write validates and sends it. This answers
   problem 1.
2. **One session per object.** A session holds every call that one object makes to the
   engine during one reconcile. The reconciler opens it, and it evaluates everything
   that the spec asks ESO to evaluate: the templates, the rewrites and the key filters.
   It receives all templates of the object in one call and renders each of them once.
   Limits then apply to the object and not to each call. A session has one time budget,
   the total time its calls may take. It also holds one slot, the permission to run:
   the number of slots caps the sessions that run at once. This answers problems 2, 6
   and 7.
3. **Several renderers.** A renderer provides the sessions and decides where the engine
   runs. The `wasm` renderer compiles the engine to WebAssembly and runs it in a
   sandbox without network or file system, one sandbox per session, with hard limits.
   This text calls the compiled engine the sandbox program. WebAssembly texts call it
   the guest, and they call the ESO controller that starts it the host. The `inline`
   renderer runs the engine directly, as fast as possible. This answers problem 3.
4. **One validating client in front of the API.** A writer must eventually record
   the built object to its destination: the Kubernetes API (ES), a provider (PushSecret),
   or YAML on standard output (esoctl). Instead of making the writer hold the plain
   Kubernetes client, we make it hold a wrapped client, validating the object before
   sending it. By separating rendering from write, the rendering process hold no client.
   This answers problem 5.
5. **ESO prints no templating error.** ESO treats every error value as unsafe. A controller
   publishes a message that it builds itself from a closed code plus details that come
   from the spec alone. One detail is the spec path, the place in the spec that
   declared the failing template, such as `spec.target.template.data["tls.crt"]` or
   `spec.target.template.templateFrom[0].secret.items[1]`. The other is the parser's
   message, when the spec itself holds the template text. This answers problem 4.

### Implementation principles

Every component follows these principles:

- **The spec decides.** The controller picks the target kind, the order of the templates
  and the place of every output from the spec, never from rendered output. A template
  decides what a field holds, and never which field changes.
- **Each step rejects what the next one must not receive.** Admission rejects specs
  that are invalid on their face, without fetching anything. Load rejects sources it
  cannot read and invalid targets. The session rejects template errors, exceeded limits
  and oversized outputs. Build rejects a value that its target cannot hold. The
  validating client rejects a changed kind, namespace or name, and privileged Secrets.
- **Values cross, objects do not.** A session receives provider data and templates, and
  it returns values. It never receives the target and never returns one. Build places
  the values into the desired object.
- **Fetch first, evaluate afterwards.** The controller fetches every `dataFrom` and
  `data` entry before it opens a session. Today's code rewrites each entry right after
  it fetches that entry.
- **No I/O inside a session.** A session holds a slot from its first call until `Close`,
  so the controller calls no provider and no API server in between. With one slot, a
  slow provider would otherwise block the templates of every other object.
- **No session without need.** An object without templates, rewrites and key filters
  opens no session. When the provider data is empty after the rewrites, the controller
  closes the session and then deletes or retains the target, as `deletionPolicy` says.
  For an existing immutable Secret, the controller renders no template, as today.
- **Each piece of work once.** No step repeats work per key or per template, so the
  cost of a render grows linearly with its size.
- **One set of types per target.** Each target has its own build function and writers,
  with no interface shared across targets. A shared type would need fields that are
  invalid for most targets. All evaluation goes through one session, and only the
  renderer behind it varies.
- **Least access.** The reconciler holds every client. It hands each component only what
  that component needs. The next section lists who gets what.

### What ESO publishes when something fails

A message must help the user and must never leak. A template can copy a secret into its
own error message, and the API server quotes rejected values in its messages. Redaction
cannot fix this, because a template can transform the secret first. The design instead
follows two rules.

- **No error value is safe.** A controller never prints, logs or returns an error that
  it received, whatever produced it. It publishes a message that it builds itself.
- **Only public parts enter that message.** What the spec states and what ESO itself
  reports are public. Everything else is sensitive, and ESO never prints it. A template
  is public only when the spec holds its text. A template from a ConfigMap or a Secret
  is sensitive.

| A message may contain | Why it is safe |
|---|---|
| A code from the closed set `tpldiag.Code`, with its constant message. | ESO wrote the message. |
| The spec path, including an inline map key. | The spec already shows it. |
| Go's parser message for a public template, such as `function "foo" not defined`. | The controller computes it from the template text alone, and the spec already shows that text. |
| The exceeded limit and its flag. | The operator configured them. |
| The rule that the validating client enforced, such as "ESO forbids bootstrap-token Secrets". | ESO wrote the message. |
| A fixed reason for an API failure, such as "Kubernetes object validation failed". | ESO wrote the message. |

A message never contains provider data, rendered output, a key that a `KeysAndValues`
template generated, anything about a template from a ConfigMap or a Secret beyond its
code, the message of a failing template function, the position of an execution failure,
or the body of an API response. No flag brings raw errors back.

Package `runtime/template/diagnostics`, imported as `tpldiag`, defines the codes. A code
wraps no other error. Each component section below lists its codes and says how its
errors travel.

**What the rules do not protect.** They stop ESO from printing secrets outside Secrets.
They do not stop a template from revealing them. A person who writes templates can make
one fail only when the password starts with `a`, then read the `Ready` condition of the
ExternalSecret. Each reconcile reveals a little more, and the spec path reveals which of
several such templates failed. ESO cannot close this channel, because it must report
whether a reconcile succeeded. This design does not change ESO's threat model. That
model already tells administrators to restrict write access to ExternalSecrets with RBAC
and policy (controls C02 and C03 in `docs/guides/threat-model.md`).

### Behaviour changes

The design costs users these changes, on every renderer:

1. On Manifest targets, two spellings of one field now behave the same. Values under
   `metadata.labels` and `metadata.annotations` become strings, a `Values` template
   honours its key, and ESO decodes each entry.
2. On Manifest targets, a template from a ConfigMap or a Secret now renders once.
   Template syntax in its output stays literal. Users who relied on the second pass must
   move that logic into the template itself.
3. Error messages change. A template written in the spec keeps Go's parser message.
   Every other failure shows ESO's own message and the spec path, and loses what Go or
   the API server said.
4. In the controller, all templates, rewrites and key filters of one object share one
   10 s budget and one slot for wasm renders.
5. A render fails when its outputs total more than 3 MiB.
6. ESO fetches every `dataFrom` entry before it rewrites any key. A failing rewrite no
   longer stops the later fetches of the same object.
7. ESO commits generator state after the session closes. A failing rewrite or template
   rolls the generated values back, as a failing fetch does today. Open question 1 asks
   whether templates should.
8. A PushSecret computes the entries of every store before it pushes anything. A
   failing key filter or rewrite therefore stops the reconcile before the first push.

Choosing `wasm` adds the costs listed under Renderers. One of them can fail an object
that works today: all calls of one object share one memory cap, and that cap now covers
rewrites, key filters and `merge` too. Nothing else changes: template syntax, functions,
output, ordering, precedence, decoding, merge behaviour and CRDs stay as they are.

## Software components and their access

The reconciler holds the Kubernetes client, the provider clients, the renderer and the
validating client. Every other component gets only what its row shows, so a mistake in
one component cannot reach further than that row.

| Component | What it does | Kubernetes API | Providers | Templates |
|---|---|---|---|---|
| Reconciler | Decides what happens to the target: delete, retain, skip, wait, create or update. Calls the other components in order. Publishes status and Events. | Reads objects, updates status, deletes targets. | Fetches. | Opens the session, calls it, closes it. |
| Load | Reads every template text and returns the templates in apply order. | Reads template sources through a source reader. That reader hides where they come from: the Kubernetes API in controllers, files in esoctl, a fake in tests. | Nothing. | Nothing. |
| Renderer, session and engine | Evaluate templates, rewrites and key filters. | Nothing. | Nothing. | Evaluate what they receive and return values. |
| Build | Makes the object to write, in memory. | Nothing. | Nothing. | Nothing. It places the values that the session returned. |
| Writers | Send the built object to its destination. | Create and update the target, through the validating client only. | `ProviderWriter` pushes. | Nothing. |
| Validating client | Validates the exact object, then calls the API. | Creates, updates and patches. | Nothing. | Nothing. |

Each component has one package. The last column says what to touch to extend it.

| Package | Owns | To add something |
|---|---|---|
| `pkg/controllers/templating` | Load: the template sources, the spec paths and the parser messages. | A source: implement `TemplateSource` and add one case in `Load`. |
| `runtime/template/v2/render` | The `Renderer` and `Session` interfaces and the types of their arguments and results. It holds no code that runs and imports no Kubernetes package. | |
| `runtime/template/v2/funcs` and `sprig` | The engine: the function map, the evaluation of templates, rewrites and key filters, and the parsing and decoding of outputs. | A template function: add it here. Every renderer gets it. |
| `runtime/template/v2/wasm` and `inline` | One renderer each, with its sessions and the limits it enforces. | A renderer: write one package that implements `render.Renderer`, and build it in the `main` of the controller or esoctl. |
| `pkg/controllers/externalsecret/target` | Build and the writers of each target. | A target: add a build function, writers, a session method and one routing case in the controller. |
| `pkg/controllers/externalsecret/validatingclient` | The only client that writers hold, and the rules for objects that reach the API. | A rule: add it here. Every writer gets it. |
| `pkg/controllers/pushsecret` | `PushPayload` and `ProviderWriter`. | |
| `runtime/template/diagnostics` | The closed error codes. | A code: add it here with its constant message. |
| `pkg/controllers/util` | Error classification and publication. | |
| `cmd/esoctl` | The file source reader and `YAMLSecretWriter`. | |

Five import rules keep these boundaries real:

- Only the controller and esoctl import renderers.
- Nothing under `runtime/template` imports a Kubernetes client or `validatingclient`.
  Only the reconciler builds a validating client, and only writers receive one.
- Only renderers import the engine. Package `esutils` stops importing it, so provider
  and generator modules no longer depend on sprig and jwx through it. Two exceptions
  exist. `pkg/controllers/templating` imports the engine to parse a failed public
  template again. The webhook provider and generator keep calling the function map
  directly.
- API modules import neither `runtime` nor controller packages.
- The sandbox program imports no `k8s.io` package. In one measurement, importing the
  Secret type grew it from 8 MB to 32 MB, and the memory it needs to start from 6 MiB
  to 16 MiB. The contract names no Kubernetes type, and a test lists the sandbox
  program's dependencies and fails on any `k8s.io` package.

## Call graphs

Each diagram follows one reconcile from top to bottom. In the diagrams of today's code,
a note names the problem that a step causes. In the diagrams of this design, a note
names what a component rejects. Admission runs before every diagram: the validating
webhook rejects specs that are invalid on their face.

The four cases run the same steps with their own concrete types:

```text
ExternalSecret → session.RenderSecret   → BuildSecret   → SecretCreateWriter or SecretUpdateWriter
ExternalSecret → session.RenderManifest → BuildManifest → manifest writers
PushSecret     → session.RenderSecret   → PushPayload   → ProviderWriter
esoctl         → session.RenderSecret   → BuildSecret   → YAMLSecretWriter
```

### ExternalSecret that targets a Secret

Today:

```mermaid
sequenceDiagram
    participant R as Reconciler
    participant P as Provider
    participant T as templating.Parser
    participant E as Engine
    participant K as Kubernetes API

    loop each dataFrom entry
        R->>P: fetch the entry
        P-->>R: secret map
        R->>R: rewrite the keys, then convert and decode
    end
    Note over R,P: problems 3 and 6. Rewrites run without limits, between provider calls
    R->>R: prepare the Secret object: managed keys, metadata, policies
    R->>T: fill the Secret object from the templates
    loop each templateFrom item, then each inline map
        T->>K: read the text, when a ConfigMap or a Secret holds it
        T->>E: evaluate the template into the Secret object
    end
    Note over T,E: problem 1. One loop loads text, evaluates it and mutates the object
    Note over E: problems 2 and 3. Converts the whole Secret per key, without limits
    T-->>R: the Secret object, filled
    R->>R: set owner and data hash, then check privileged types
    R->>K: create or update the Secret
    Note over R,K: problem 5. The check and the write are two separate calls
    Note over R: problem 4. On failure, the published text can quote templates or values
```

In this design:

```mermaid
sequenceDiagram
    participant R as Reconciler
    participant P as Provider
    participant L as Load
    participant S as Session
    participant B as Build
    participant W as Writer
    participant V as Validating client
    participant K as Kubernetes API

    R->>P: fetch every dataFrom and data entry
    P-->>R: one secret map per entry
    R->>L: Load
    L->>K: read the ConfigMaps and Secrets that hold template text
    L-->>R: every template, in apply order
    Note over L: rejects a source it cannot read, an invalid target or templateAs
    R->>S: Open
    R->>S: RewriteKeys and MergeSecretMap, entry by entry
    S-->>R: new keys and merged secret maps
    R->>R: convert, validate and decode. The result is the provider data
    R->>S: RenderSecret
    S-->>R: templated data, labels and annotations
    R->>S: Close
    Note over S: rejects a failing rewrite or template, an exceeded limit, an oversized output
    R->>B: BuildSecret
    B-->>R: the Secret to write
    Note over B: applies policies, type, metadata, owner and data hash. Runs no template
    R->>W: Write
    W->>V: Create or Update, with the expected identity
    Note over V: rejects another kind, namespace or name, and privileged Secret types
    V->>K: create or update the Secret
    W-->>R: created, updated or unchanged
```

Three things change. Every fetch comes before any evaluation. The session is the only
place that evaluates, so one slot and one time budget cover the whole object. The check
against privileged Secrets moves into the call that writes.

### ExternalSecret that targets a ConfigMap or a custom resource

Today:

```mermaid
sequenceDiagram
    participant R as Reconciler
    participant T as templating.Parser
    participant E as Engine
    participant K as Kubernetes API

    Note over R: fetch and rewrites run as for a Secret
    R->>R: make a scratch object. Under a Merge creation policy it holds every live field
    loop each templateFrom entry
        alt literal
            R->>E: evaluate, parse the output as YAML, set it in the scratch object
        else ConfigMap or Secret
            R->>T: fill a temporary Secret from the entry
            T->>K: read the ConfigMap or Secret that holds the text
            T->>E: evaluate each item into the temporary Secret (first pass)
            R->>E: evaluate those outputs again, into the scratch object (second pass)
            Note over R,E: problem 7. The second pass runs provider data as template code
        end
    end
    R->>E: evaluate the inline maps into the scratch object
    R->>R: copy content, labels and annotations onto the live object
    R->>K: create or update the object
```

In this design:

```mermaid
sequenceDiagram
    participant R as Reconciler
    participant S as Session
    participant B as Build
    participant W as Writer
    participant V as Validating client
    participant K as Kubernetes API

    Note over R: fetch, Load, Open and rewrites run as for a Secret
    R->>S: RenderManifest
    S-->>R: one value per template, with its target and key
    R->>S: Close
    Note over S: renders each template once. Rejects what it rejects for a Secret
    R->>B: BuildManifest
    B->>B: set each value at its target, in template order
    B-->>R: the object to write
    Note over B: rejects a value that its target cannot hold
    R->>W: Write
    W->>V: Create or Update, with the expected identity
    Note over V: rejects another kind, namespace or name, and privileged Secret types
    V->>K: create or update the object
```

The engine no longer receives the object. It returns values, and Build places them. The
second pass disappears, because every template goes through one call that renders it
once.

### PushSecret

Today:

```mermaid
sequenceDiagram
    participant R as Reconciler
    participant T as templating.Parser
    participant E as Engine
    participant K as Kubernetes API
    participant P as Provider

    R->>K: read the source Secrets
    loop each source Secret
        R->>T: template a copy of the source Secret
        T->>K: read the text, when a ConfigMap or a Secret holds it
        T->>E: evaluate each template into the copy
        loop each store
            R->>R: filter the keys, then rewrite them
            R->>P: push each entry
        end
        Note over R,P: problems 3 and 6. Filters and rewrites run without limits, between pushes
    end
```

In this design:

```mermaid
sequenceDiagram
    participant R as Reconciler
    participant L as Load
    participant S as Session
    participant W as ProviderWriter
    participant K as Kubernetes API
    participant P as Provider

    R->>K: read the source Secrets
    R->>L: Load
    L->>K: read the ConfigMaps and Secrets that hold template text
    L-->>R: every template, in apply order
    loop each source Secret
        R->>S: Open
        R->>S: RenderSecret, with the source Secret's data as provider data
        S-->>R: templated data, labels and annotations
        loop each store and each dataTo entry
            R->>S: FilterKeys, then RewriteKeys
            S-->>R: the keys to push and their new names
        end
        R->>S: Close
        Note over S: rejects a failing template, key filter or rewrite before the first push
        R->>R: build the PushPayload
        R->>W: Write
        W->>P: push each entry
        W-->>R: what it pushed
    end
```

The session closes before the first push. A PushSecret therefore holds its slot for
evaluation alone, and never while a provider answers.

### esoctl

Today:

```mermaid
sequenceDiagram
    participant C as esoctl
    participant F as Files
    participant T as templating.Parser
    participant E as Engine

    C->>F: read the spec, the data and the template sources
    C->>T: fill a Secret object from the templates
    T->>E: evaluate each template into the Secret object
    T-->>C: the Secret object, filled
    C->>C: print the Secret as YAML
```

In this design:

```mermaid
sequenceDiagram
    participant C as esoctl
    participant F as Files
    participant L as Load
    participant S as Session (inline)
    participant B as Build
    participant W as YAMLSecretWriter

    C->>F: read the spec and the data
    C->>L: Load, with a file source reader
    L->>F: read the template sources
    L-->>C: every template, in apply order
    C->>S: Open, RenderSecret, Close
    S-->>C: templated data, labels and annotations
    C->>B: BuildSecret, without an existing Secret
    B-->>C: the Secret
    C->>W: Write
    W->>W: print the Secret as YAML
```

esoctl runs the code of the controller with three replacements: a file source reader,
the `inline` renderer and a writer that prints.

The next sections describe each component, in the order of these diagrams.

## Reconciler

The reconciler keeps what it owns today. It decides whether to delete, retain, skip,
wait, create or update the target, and it publishes status, Events and requeues. Only
create and update reach Build, and each picks its writer.

The spec decides the kind of target. Without `spec.target.manifest` the target is a
Secret. With it the target is a Manifest, for a ConfigMap as for a custom resource. A
`manifest` cannot name the core `v1` Secret: admission and the controller refuse it
today, and the design keeps that.

For a Secret, the calls of the first call graph read like this in Go:

```go
fetched, err := r.fetch(ctx, es)                     // one secret map per entry
loaded, err := templating.Load(ctx, reader, es)      // every template, text loaded
session := r.Renderer.Open(ctx)
defer session.Close()
providerData, err := r.rewrite(session, es, fetched) // RewriteKeys, MergeSecretMap
data, labels, annotations, err := session.RenderSecret(providerData, loaded.Templates())
session.Close()                                      // frees the slot before the write
secret, err := target.BuildSecret(es, existing, providerData, data, labels, annotations)
result, err := writer.Write(ctx, secret)             // through the validating client
```

- `r.fetch` calls the providers for every `dataFrom` and `data` entry. It returns one
  secret map per entry, as the provider gave it.
- `r.rewrite` sends the rewrites of each entry through the session. It then converts,
  validates, decodes and merges the entries, as today. The result is the provider data.
- `Close` appears twice on purpose. The explicit call frees the slot before the write,
  and the deferred call covers the error paths.
- The reconciler commits generator state after the session closes. Open question 1
  covers the consequence.

### Errors

The reconciler publishes every failure, whichever component reported it:

- **Template errors.** A session reports the index of the failing template or rewrite.
  The reconciler turns that index into the spec path that Load recorded.
- **Parser messages.** When a public template fails with `Parse`, the controller parses
  that one template again in its own process and keeps Go's message, without its
  position. Parsing executes nothing, and the spec bounds the size of the text. In one
  measurement, Go parsed 1 MiB of nested actions in 130 ms.
- **Publication.** The controller builds one message and uses it for the Event, the
  status condition and the log. It reads the code, spec path and parser message from
  ESO's own error type. An error of any other type adds nothing, so the message falls
  back to the fixed text of the failed step. For example: `could not render template:
  template parsing failed at spec.target.template.data["config.yaml"]: function "foo"
  not defined`.
- **Returned errors.** Before `Reconcile` returns or logs an error, it replaces the
  error with a copy that has no cause.

## Load

Load translates the template part of the spec once. Later steps never interpret the
spec's flexible fields again.

- **Sources.** Each template source implements `TemplateSource`, which loads one
  template text and reports its spec path. Three exist: `StaticSource` for inline and
  literal text, `ConfigMapKeySource` and `SecretKeySource`. They read through the
  source reader, a `SourceReader`. Load keeps the text and drops the source object.
- **Order.** Load returns the templates in a fixed order, and a later template
  overwrites an earlier one on the same key. `templateFrom` entries come first, in list
  order. Inside one entry, ConfigMap items come before Secret items, and the literal
  comes last. Manifest targets keep today's exception and run the literal first. Inline
  maps (`data`, `labels`, `annotations`) come after `templateFrom`. Load sorts their
  keys so that every run is identical.
- **Targets.** Load checks the `target` string of each template once. A Secret accepts
  `Data` (the default), `Labels` or `Annotations`, in any letter case. Load rejects
  paths such as `spec.foo` there, so a Secret template cannot reach arbitrary fields.
  A Manifest also accepts paths.
- **Result.** Load returns each template with its spec path and a mark that says
  whether the spec itself holds its text. A template without that mark is sensitive.
  The session receives the templates alone. The controller keeps the spec paths, so
  that an error can name the failing template.

Each spec field becomes one `Template`:

| Spec field | `Text` | `Target` | `Key` | `TemplateAs` |
|---|---|---|---|---|
| `template.data[k]` | the value | `Data` | `k` | `Values` |
| `template.metadata.labels[k]` | the value | `Labels` | `k` | `Values` |
| `template.metadata.annotations[k]` | the value | `Annotations` | `k` | `Values` |
| `templateFrom[i].literal` | the literal | `templateFrom[i].target` | none | `KeysAndValues` |
| `templateFrom[i].configMap.items[j]` | the content of that ConfigMap key | `templateFrom[i].target` | the item's `key` | the item's `templateAs` |
| `templateFrom[i].secret.items[j]` | the content of that Secret key | `templateFrom[i].target` | the item's `key` | the item's `templateAs` |

### Errors

Load returns one of three codes with the spec path of the entry:

| Code | When |
|---|---|
| `InvalidTarget` | The kind of target does not accept the `target` string. |
| `InvalidScope` | `templateAs` holds an unknown value. |
| `UnsupportedEngine` | `engineVersion` names an engine other than `v2`. |

A source that Load cannot read is an API failure. Its message carries a fixed reason and
the spec path, as the Writers section describes for every API call.

## Session

### Why a session

One object asks ESO to evaluate several things in one reconcile: the rewrites of each
`dataFrom` entry, the key filters of a PushSecret and the templates. Evaluated call by
call, each would wait for its own turn and get its own limits. The cost of one object
would then grow with its number of calls, and no limit would cover the object.

A session groups every call of one object. The object then gets:

- **One slot.** The session takes its slot at its first call and keeps it until `Close`.
  The object waits in the queue once. An object that opens no session never waits.
- **One time budget.** The clock starts when the session gets its slot, so waiting
  consumes no budget. A session that passes its deadline closes itself, so a missing
  `Close` cannot hold a slot forever.
- **One sandbox.** Under `wasm`, every call of the session runs in the same sandbox, and
  no other object ever uses that sandbox.
- **No way around.** Only a session evaluates templates, rewrites and key filters, so no
  controller path escapes the limits.

A renderer owns its sessions and the limits it enforces. No shared function sits between
the reconciler and the renderer, and the conformance tests hold every renderer to these
rules.

### Contract

Package `render` defines the one way to evaluate what a spec contains. It holds types
and interfaces only. The code that runs lives in the engine and the renderers.

```go
package render

// Renderer provides sessions. main builds one renderer and hands it to the reconcilers.
type Renderer interface {
	Open(context.Context) Session // the context can end the session early, for example at shutdown
}

// Session evaluates everything that the spec of one object asks ESO to evaluate,
// during one reconcile. One goroutine uses it, one call at a time.
type Session interface {
	// FilterKeys returns the keys that the regexp matches, in the order given.
	FilterKeys(keys []string, matchRegexp string) (FilteredKeys, error)

	// RewriteKeys applies the rewrites in order. It returns one new key per key.
	RewriteKeys(keys []string, rewrites []KeyRewrite) (RewrittenKeys, error)

	// MergeSecretMap parses each value as a JSON object and merges their contents.
	MergeSecretMap(secretMap map[string][]byte, merge MergeRewrite) (MergedSecretMap, error)

	// RenderSecret evaluates each template once. It returns what they wrote, by target.
	RenderSecret(providerData map[string][]byte, templates []Template) (
		data TemplatedData, labels TemplatedLabels, annotations TemplatedAnnotations, err error)

	// RenderManifest does the same for a ConfigMap or a custom resource.
	// It returns one value per template, in template order.
	RenderManifest(providerData map[string][]byte, templates []Template) (TemplatedManifest, error)

	// Close frees the slot. The reconciler calls it before it writes. A second call does nothing.
	Close()
}

type (
	FilteredKeys         []string
	RewrittenKeys        []string
	MergedSecretMap      map[string][]byte
	TemplatedData        map[string][]byte // goes to .data
	TemplatedLabels      map[string]string // goes to metadata.labels
	TemplatedAnnotations map[string]string // goes to metadata.annotations
	TemplatedManifest    []TemplatedValue
)

// Template is one template of the spec, with its text loaded.
type Template struct {
	Text       string     // the template text
	Target     string     // "Data", "Labels", "Annotations", or a path such as "spec.tls" on a Manifest
	Key        string     // templateAs Values: the key that receives the output
	TemplateAs TemplateAs // Values: the output is one value. KeysAndValues: it is a YAML map of entries
	Decoding   Decoding   // valuesDecodingStrategy, applied to each value
}

// TemplatedValue is what one template rendered for a Manifest, and where it goes.
type TemplatedValue struct {
	Target string // copied from the template
	Key    string // copied from the template. Empty: Value is a map to merge into Target
	Value  any    // a string, or parsed YAML: a map, a list, a number or a bool
}

// KeyRewrite is one rewrite entry that renames keys. Exactly one field holds a value.
type KeyRewrite struct {
	Regexp    *RegexpRewrite    // rewrite[].regexp: {source, target}
	Transform *TransformRewrite // rewrite[].transform: {template}
}

// MergeRewrite is rewrite[].merge, field for field:
// into, priority, priorityPolicy, conflictPolicy and strategy.
type MergeRewrite struct{ /* ... */ }

// TemplateError says which template or rewrite failed and why. It carries no text.
type TemplateError struct {
	Index int          // position in templates or in rewrites
	Code  tpldiag.Code
}
```

The argument types copy the API's fields one for one. Package `render` cannot use the API
types themselves. The sandbox program links `render`, and the API package would bring the
Kubernetes packages with it.

### What each method takes and returns

Every method takes two arguments. The first is what ESO already holds. The second is
the part of the spec to apply to it.

| Method | First argument: what ESO holds | Second argument: from the spec | Returns |
|---|---|---|---|
| `FilterKeys` | The key names of a PushSecret's source Secret. | `dataTo[].match.regexp` | The names that match. |
| `RewriteKeys` | The key names of one `dataFrom` entry, or the filtered keys of a PushSecret. | Consecutive `rewrite[]` entries of kind `regexp` or `transform`. | One new name per key, in the same order. |
| `MergeSecretMap` | The secret map of one `dataFrom` entry. | One `rewrite[].merge` entry. | The merged keys and values. |
| `RenderSecret` | The provider data. | The templates of `target.template`, in apply order. | The templated `data`, `labels` and `annotations`. |
| `RenderManifest` | The provider data. | The same. | One value per template, with its target and key. |

The same calls with values:

```text
FilterKeys(["db-host", "db-pass", "tls.crt"], "^db-")
    → ["db-host", "db-pass"]

RewriteKeys(["db-host", "db-pass"], [regexp{source: "^db-", target: "prod/"}])
    → ["prod/host", "prod/pass"]

RewriteKeys(["db-host"], [transform{template: "{{ .value | upper }}"}])
    → ["DB-HOST"]

MergeSecretMap(
    {"app/db": `{"host":"db.local","port":"5432"}`, "app/api": `{"token":"abc"}`},
    merge{})
    → {"host": "db.local", "port": "5432", "token": "abc"}

MergeSecretMap(the same secret map, merge{strategy: JSON, into: "config"})
    → {"app/db": ..., "app/api": ..., "config": `{"host":"db.local","port":"5432","token":"abc"}`}

RenderSecret(
    {"password": "s3cr3t"},
    [{Text: "postgres://u:{{ .password }}@db", Target: "Data", Key: "url", TemplateAs: Values}])
    → data {"url": "postgres://u:s3cr3t@db"}, labels {}, annotations {}

RenderManifest(
    {"cert": "..."},
    [{Text: "certificate: {{ .cert }}", Target: "spec.tls", TemplateAs: KeysAndValues}])
    → [{Target: "spec.tls", Value: {certificate: "..."}}]
```

### Rewrites, merges and key filters

Today both controllers evaluate rewrites and key filters in their own goroutine. They
cap the size of the result, and nothing caps time or memory. The design sends them
through `RewriteKeys`, `MergeSecretMap` and `FilterKeys`.

`rewrite[]` is one ordered list, and each entry works on the output of the previous one.
`RewriteKeys` therefore takes one list that mixes `regexp` and `transform` entries:

```text
RewriteKeys(["db-host"], [transform{"{{ .value | upper }}"}, regexp{"^DB-" → "prod/"}])
    → ["prod/HOST"]
RewriteKeys(["db-host"], [regexp{"^DB-" → "prod/"}, transform{"{{ .value | upper }}"}])
    → ["DB-HOST"]
```

A `merge` entry differs from the two others. It reads the values, parses each as a JSON
object, merges their contents and changes the number of keys. Conflicts and priorities
behave as today. It runs no pattern and no template, and its risk is memory: parsing
JSON into Go maps takes many times the size of the JSON. It gets its own method,
`MergeSecretMap`, so that the session bounds it too. A list such as
`[regexp, merge, transform]` makes three calls in the same session.

Providers evaluate `dataFrom[].find.name.regexp` themselves, while they list secrets.
The design leaves it there. A session cannot reach provider code, and out-of-tree
providers own that check on their side.

The webhook provider and generator render their own URL, body and header templates. This
design leaves them as they are today, outside the contract and without limits. ESO v2
will rethink or remove them.

### Rendering

`RenderSecret` and `RenderManifest` run the same engine code:

1. It parses each distinct template text once, evaluates each template once, in order,
   and stops at the first failure. A missing key fails a template, as today. It does
   not fail a `transform` rewrite, as today.
2. It reads each output. The output of a `Values` template is the value itself. The
   engine parses the output of a `KeysAndValues` template as a YAML map and takes its
   entries.
3. It decodes each value when the template declares a decoding strategy such as Base64.
4. For a Secret, it files each value under `data`, `labels` or `annotations`. A later
   template overwrites an earlier one on the same key. For a Manifest, it returns the
   values in template order, and Build applies that order.

On a Manifest, the engine returns strings for `Data`, `Labels` and `Annotations`, and
for the paths `metadata.labels` and `metadata.annotations`. For any other path it parses
the output as YAML and keeps the YAML type. The sandbox program returns the values
alone, and the session copies `Target` and `Key` from the templates that the controller
gave it.

The engine caps each output at 1 MiB and their total at 3 MiB. That total is the largest
write the API server accepts by default, so a legitimate render stays below it. The
engine also caps the keys that one `RewriteKeys` call returns at 1 MiB.

All parsing of template output happens in the engine. YAML aliases therefore expand
inside the renderer, under its limits. The controller parses no YAML and decodes nothing
that a template wrote.

### Cost of a render

Issue #7037 came from work repeated for every key. This design does each piece of work
once per render:

- A session receives the provider data once per render, not once per template.
- For a Secret, the engine writes each entry straight into three Go maps. It never
  holds or converts the target.
- For a Manifest, Build walks the object's tree along each path and sets the value
  there.
- The engine parses the output of a `KeysAndValues` template once.

Render time therefore grows linearly with the number of entries and the size of the
data. Manifest placement also grows with path depth.

### Errors

Every method returns either its full result or one error, never both. That error is a
`TemplateError`: an index and a code, and nothing else. The engine drops Go's error text
entirely, because that text can quote data. No text crosses back from a renderer, so a
faulty renderer has no field to leak through. The index names the failing template or
rewrite, never the key it was working on.

| Code | When |
|---|---|
| `Parse` | A template text does not parse. |
| `Execute` | A template or a `transform` rewrite fails while it runs. |
| `OutputLimit` | One output passes 1 MiB, or the outputs of one render pass 3 MiB. |
| `Decode` | A value does not decode with its decoding strategy. |
| `YAML` | An output that must be YAML does not parse. |
| `RewriteRegexp` | A `regexp` rewrite fails, for example on a pattern that does not compile. |
| `RewriteMerge` | A `merge` rewrite fails, for example on a value that holds no JSON object. |
| `FilterRegexp` | A key filter fails, for example on a pattern that does not compile. |

## Renderers

A renderer decides where the engine runs. Every template renders on any renderer and
produces the same output, unless one of the costs below applies. The choice trades speed
against safety.

| Renderer | Where the engine runs | What you get | What it costs |
|---|---|---|---|
| `wasm` | In one WebAssembly sandbox per session, inside the controller process. wazero, a pure-Go runtime, hosts it. | Safety. The runtime enforces the deadline and the memory cap, and one object cannot see another object's memory. | CPU, a memory cap that large templates can hit, and no file system. Details follow. |
| `inline` | In the calling goroutine. | Speed. This is today's engine, with one call for all templates of a target. | No enforcement. Go cannot stop a goroutine or cap its memory, so this renderer only checks the deadline between two templates. It has no slots. |

Two more renderers fit the contract. Nobody has built them, and the reasons matter:

| Not built | How it would run | Why not now |
|---|---|---|
| Worker process per session | A child process capped with `RLIMIT_DATA`, started in about 6 ms. | It gives the guarantees of `wasm` and runs faster, but it puts a second binary in every image and downstream Dockerfile. |
| Another container or a service | A long-lived renderer behind a socket. | The kernel caps the container, not the session. One hostile template gets the container killed with every render in flight, and the kubelet restarts it with growing delays. It also adds a container to every packaging and sends secrets outside the process. |

Selection happens once, in `main`. The controller reads `--template-renderer`, which
defaults to `wasm`, builds that renderer with its limits and hands it to the reconcilers.
`main` also gives the renderer the template delimiters. Today the flags
`--template-left-delimiter` and `--template-right-delimiter` set them through package
variables. They apply to the templates of a target and not to `transform` rewrites, as
today. Startup fails if the renderer cannot start. No package keeps a global
renderer, so each test builds the one it needs.

esoctl builds `inline` and sets no time limit. A CLI has no other tenant to
protect, it must start fast, and its user watches the run and can interrupt it.

### How `wasm` runs a session

The build system (`make generate`) compiles the engine to a WebAssembly module
(of about 14 MB) to become sandboxed, and embeds it in the binary.
The controller compiles it once at startup.

For each session the renderer:

1. starts one sandbox with the configured memory at the first call (Estimated <20ms);
2. writes each call as one request to the sandbox program, which serves requests in a
   loop;
3. reads one response per request: the values that the call produced;
4. destroys the sandbox at `Close`, or when the deadline passes.

A call into a running sandbox costs less.
In one measurement with a small test program, a call that started a sandbox took about
6 ms, and a later call into the same sandbox took about 0.3 ms.

Each response carries a marker prefix, so text that a template function prints by
accident cannot pass for a result. wazero stops the sandbox program when the deadline
passes, even in the middle of a loop. The sandbox has no network, so it cannot reach the
API server or leak in any other way.

Three functions run in the controller instead of the sandbox, because WebAssembly makes
them too slow or too memory-hungry: RSA key generation, DSA key generation, and the
scrypt step of `derivePassword`. Their cost does not depend on template input, and each
checks the deadline before it starts.

I am considering removing those in the future, making them an out-of-tree provider
or generator instead!

### What `wasm` costs

- **CPU.** Every session pays one sandbox start. In one earlier measurement, 400
  templates took 265 ms in WebAssembly against 23 to 29 ms in process. On architectures
  without wazero's compiler, such as ppc64le and s390x, wazero interprets the sandbox
  program and runs about 10 times slower. However, these architecture are not testable
  in CI, we cannot guarantee performance. Any help is welcomed there.
- **Memory cap.** A session gets 32 MiB by default, for all its calls together. Parsing
  more than about 100 KiB of YAML with `fromYaml` needs a higher
  `--template-render-memory`. In one measurement, 1 MiB of JSON through `fromJson`
  needed 29 MiB, and a `merge` rewrite parses JSON the same way. Parsing
  `KeysAndValues` outputs in the sandbox counts too. In one measurement, it needed
  6 MiB more than returning the bytes, both for an output of 1 MiB with 4,000 entries
  and for a dense output of 100 KiB. No measurement covers many calls in one sandbox
  yet. The benchmark must confirm all of this with the real sandbox program.
- **No file system.** The sandbox program sees only the controller's `TZ` variable. A
  controller that takes its time zone from `/etc/localtime` renders times in UTC.

### Limits

| Flag | Default | What it bounds | Who enforces it |
|---|---|---|---|
| `--template-render-timeout` | `10s` | The total time of all calls of one session. Waiting for a slot does not count. Zero disables it, which is what esoctl uses. | The session sets the deadline when it gets its slot. `wasm` stops the sandbox at the deadline. `inline` checks it between templates. |
| `--template-max-concurrent-renders` | `1` | The number of sessions that hold a slot. | `wasm`. `inline` has no slots. |
| `--template-render-memory` | `32` MiB, from 16 to 4096 | The memory of one session's sandbox. | `wasm`. `inline` cannot. |

Operators who raise `--concurrent`, the number of reconcile workers, should raise
`--template-max-concurrent-renders` with it. The ExternalSecret and PushSecret
controllers each run `--concurrent` workers, and a worker holds one session at a time.
Values above 2 × `--concurrent` therefore change nothing.

Under `wasm`, evaluation uses at most slots × memory of the controller's memory. The
three controller-side functions add at most one call per slot, and scrypt is the largest
at 32 MiB. The renderer also caps the sandbox program's stdout and stderr.

Outside the sandbox, the `wasm` renderer decodes one response of at most 3 MiB per
render. That work grows linearly with the response. In one measurement, 1 MiB of dense
JSON took 86 ms to parse and kept 21 MiB.

### Errors

A renderer adds three codes to those of the session:

| Code | When |
|---|---|
| `TimeBudget` | The session passed its deadline. |
| `MemoryLimit` | The sandbox reached its memory cap. |
| `Crashed` | The sandbox program stopped for any other reason. |

These codes name no template, because the renderer cannot tell which one was running.
Tracing may show that later. The message names the exceeded limit and its flag.

## Build

Build makes the object to write, in memory. It reads nothing from Kubernetes, providers
or files, and it runs no template code, so tests can run it without a cluster. It
returns an object only if every step succeeded, so no partial object reaches a writer.

### `BuildSecret`

`target.BuildSecret(es, existing, providerData, data, labels, annotations)` returns a
`*corev1.Secret`. It applies the rules that today's `mutationFunc` and `ApplyTemplate`
apply, in one function:

1. It starts from a deep copy of the existing Secret on update, or from a new object on
   create.
2. It removes the keys, labels and annotations that this ExternalSecret managed before.
3. It sets what needs no template: the immutable flag, the Secret type, and the labels,
   annotations and finalizers that the spec declares.
4. It applies the two policies. The creation policy decides whether existing keys stay.
   The template's merge policy decides whether provider data goes in. With the
   defaults, neither does.
5. It adds what the templates wrote. A templated key wins over provider data and over
   an existing key.
6. It sets the owner reference and ESO's management metadata, which includes a hash of
   the final data.

### `BuildManifest`

`target.BuildManifest(es, existing, providerData, templated)` returns an
`*unstructured.Unstructured`. It keeps the three sources that
`applyTemplateToManifest` separates today:

- **The ExternalSecret declares the identity** and the labels and annotations it owns.
- **The live object keeps the rest of its metadata.** Build drops the labels and
  annotations that this ExternalSecret set before and no longer declares.
- **Rendering supplies the content.** Build applies the templated values to a scratch
  tree that holds no metadata. Under a Merge creation policy, that tree starts with
  every live field except metadata. Build then copies the content, the labels and the
  annotations onto the object. Anything else that a template aimed at under `metadata`
  has nowhere to land, and the controller reports it in an Event, as today.

Build applies the templated values in order, and a later value overwrites an earlier
one:

```go
for _, v := range templated { // template order
	err := setValue(scratch, v.Target, v.Key, v.Value)
}
```

A value with a `Key` goes under that key of its target. A value without a `Key` is a
map, and Build merges its entries into what the target holds. Two spellings of one field
reach the same place: `Labels` with key `team` equals `metadata.labels.team`.

Without a template, Build puts the provider data under `data` for a ConfigMap and under
`spec.data` for any other kind, as today. It ends like `BuildSecret`: owner reference,
management metadata and a hash of the content.

Today's code has finer placement rules, such as replacing a one-segment path entirely
and merging one level deep elsewhere. Characterization tests pin them before Manifest
targets switch to the new code. Behaviour change 1 lists what changes on purpose.

### PushSecret and esoctl

A PushSecret builds no Kubernetes object. The controller copies the source Secret in
memory, adds what the templates wrote, and builds a `PushPayload`. The payload holds
deep copies of the PushSecret and of the templated source Secret, hands out copies, and
lists the entries to push to each store. The controller computes those entries inside
the session: for each store and each `dataTo` entry it converts the keys, calls
`FilterKeys`, then `RewriteKeys`. `PushPayload` is also the intended input of the future
provider v2 API.

esoctl calls `BuildSecret` without an existing object.

### Errors

Build has one code, `Apply`. It reports a value that its target cannot hold, for
example a path that runs through a field which holds a string. The message carries the
spec path of the template that produced the value.

## Writers and the validating client

The last code that touches an object must validate it. A check at any earlier point
could miss a later change. The design puts that check inside the API call itself.

### Writers

- **Secret writers.** `SecretCreateWriter` and `SecretUpdateWriter` implement one
  interface, `KubernetesSecretWriter`, with
  `Write(ctx, *corev1.Secret) (KubernetesWriteResult, error)`. The reconciler builds
  each writer with the identity it expects, and the writer hands that identity to the
  validating client. The result is `WriteCreated`, `WriteUpdated`, `WriteUnchanged` or
  `WriteMetadataOnly`. The update writer first compares the Secret with the existing
  one. If they differ, it chooses what to send: the full object, or only metadata when
  the Secret is immutable. It sends that exact object through the validating client.
- **Manifest writers.** They follow the same shape and use the same validating client.
- **esoctl.** `YAMLSecretWriter` prints the Secret as YAML. It holds no validating
  client and applies none of its rules. Nothing reaches a cluster, and the user reads
  the output.
- **PushSecret.** `ProviderWriter.Write(ctx, *PushPayload) (PushResult, error)` does the
  provider-side work alone. It applies the update policy, calls the provider's
  `PushSecret` and records partial success. The Secret rules of the validating client
  do not apply, because a provider does not interpret Kubernetes token types.

Writers return a result and never emit Events or set status. The controller turns the
result into Events, conditions and requeues.

### The validating client

Package `validatingclient` wraps the Kubernetes client. A writer receives a validating
client and never a plain one, so it has no other way to reach the API server.

```go
package validatingclient

type Client struct{ raw client.Client } // no other package can read raw

func New(raw client.Client) Client

// Create validates obj against want and then calls the API. Update and Patch do the same.
func (c Client) Create(ctx context.Context, obj client.Object, want Identity) error
```

Each call applies two rules to the object it receives:

- **Identity.** It rejects an object whose kind, namespace or name differs from `want`,
  the identity that the controller expects.
- **Privileged Secrets.** It rejects two Secret types that Kubernetes turns into
  credentials: `bootstrap.kubernetes.io/token`, and
  `kubernetes.io/service-account-token` with the `kubernetes.io/service-account.name`
  annotation.

The separate package buys four things:

- **A writer cannot skip the check.** It holds no plain client, and Go hides `raw` from
  every other package. A writer that tries to bypass the check does not compile.
- **The check sees the exact object.** Validation and the API call are one function, so
  nothing can change the object in between.
- **The rules follow the object, not the writer.** Any core `v1` Secret gets the Secret
  rules, whichever writer sends it, and whether a typed or an unstructured value holds
  it.
- **One place to test and review.** A new writer adds no validation code, and a new
  rule reaches every writer.

The reconciler keeps the plain client, because it reads objects and updates status. It
builds the validating client and hands it to the writers alone.

### Errors

Two kinds of failure come out of a write:

- **A rule of the validating client.** The message names the rule, such as "ESO forbids
  bootstrap-token Secrets". ESO wrote that text.
- **An API error.** The code that calls the API maps the error to a fixed reason, such
  as "Kubernetes object validation failed". The original error stays attached only so
  that the controller can still branch on it, for example to requeue on a conflict. The
  controller never prints it.

## Tests

- **Characterization.** Before a kind of target switches to the new code, tests record
  today's output, including the placement rules of Manifest targets. The new code first
  runs beside the old path, and the tests compare both outputs.
- **Validating client.** One suite sends allowed and forbidden objects through every
  method of the validating client, as typed and as unstructured values, and expects the
  same verdict from each.
- **Linear cost.** A test renders 100 and 400 entries and fails if allocations grow more
  than 6 times. It covers `Values` and `KeysAndValues` templates on every target, and it
  grows the provider data with the entry count. That last point catches per-template
  copies of the data, which the test in #7046 missed.
- **Renderer conformance.** One suite runs every renderer. Each must produce the output
  of `inline` for every templated example in `docs/` and return the same codes. For a
  Manifest, each returned value must carry the target and key of its template.
- **Hostile templates.** A renderer that claims to enforce limits also runs an engine
  built with `-tags esosandboxtest`. That build adds deliberately unbounded functions.
  Each must fail alone and leave the renderer able to serve the next session. A costly
  regexp in a rewrite or a key filter, and a large `merge`, must fail the same way.
  These tests are too heavy under `-race` for `make test`, so `make test.sandbox` and a
  separate CI workflow run them.
- **Hostile outputs.** A template whose YAML output expands through aliases past the
  output cap, or whose outputs total more than 3 MiB, must fail inside the renderer.
- **Sessions.** An object with several rewrites takes one slot and one sandbox. An
  object without templates, rewrites and key filters takes none. A session that nobody
  closes frees its slot at its deadline.
- **Other packages** test against `inline`.
- **No leak.** Tests place a canary string in provider data, generated keys, templates
  from ConfigMaps and Secrets, function arguments and API rejections. The canary must
  appear in no Event, condition, log or error that `Reconcile` returns (formatted with
  `%v`, `%+v` and `%#v`), on every renderer. A fake renderer that returns the canary
  inside its error must leak nothing either.

## Open questions

1. **Should a failing template roll generator state back?** A generator can create
   something real, such as a token at a cloud provider. ESO records each creation, so
   that it can clean the previous one up later. Today ESO commits that record when the
   fetch ends, before templates run. A template that fails afterwards leaves the old
   value in the Secret, and ESO cleans that value up after
   `--generator-gc-grace-period`, two minutes by default. This design commits after the
   session closes. A failing rewrite or template then cleans the new value up and keeps
   the old one. The commit must move after the rewrites in any case, because a failing
   rewrite rolls back today. The undecided part is whether templates follow. The
   alternative commits between the rewrites and the render, which costs API calls while
   the session holds its slot.
2. **One session per source Secret, or one per PushSecret?** A PushSecret can select
   several source Secrets with a label selector. Today's loop templates and pushes them
   one after the other. This text opens one session per source Secret, which keeps that
   loop: each session closes before its pushes start. One session for the whole
   PushSecret would put all source Secrets under one slot and one time budget. It would
   also turn the loop into "render all, then push all".

## Migration

1. Add characterization tests for Secret, Manifest targets, PushSecret and esoctl.
2. Add the `validatingclient` package and send the controller's existing target writes
   through it. This step depends on no other step, and it already protects today's
   code.
3. Extract the error codes, `render`, the engine and the `inline` renderer from the
   current code. The old entry point `v2.Execute` and the rewrites take a session, and
   `main` builds the renderer. Behaviour stays the same.
4. Add the `wasm` renderer, with one sandbox per session, and `--template-renderer`.
   The default stays `inline` for now. This step does not depend on steps 5 to 10, so
   two people can work in parallel.
5. Fetch every `dataFrom` entry before any rewrite. Send rewrites and merges through
   the session, and commit generator state after it closes.
6. Add the template sources, the source readers and `Load`.
7. Switch Secret targets: `Load`, `session.RenderSecret`, `BuildSecret` and writers.
8. Switch esoctl to the file source reader and `YAMLSecretWriter`.
9. Switch PushSecret to `session.RenderSecret`, `session.FilterKeys`,
   `session.RewriteKeys`, `PushPayload` and `ProviderWriter`. The controller computes
   the entries of every store inside the session.
10. Switch Manifest targets: `session.RenderManifest`, `BuildManifest` and writers.
    This step removes the second evaluation.
11. Remove what nothing calls any more: the merge methods of `templating.Parser`,
    `ExecFunc`, `v2.Execute`, the rewrite functions of `esutils`, and the temporary
    Secret that Manifest targets used for staging.
12. Benchmark 50 to 400 entries per target, `templateAs` kind and renderer, objects
    with one to five rewrites, sessions with many calls, and `KeysAndValues` outputs up
    to 1 MiB. Optimize only what the benchmarks show, and never move validation away
    from the validating client.
13. Set the defaults of `--template-render-memory` and
    `--template-max-concurrent-renders` from the benchmark, then make `wasm` the
    controller default.

## Rejected alternatives

| Alternative | Why the design rejects it |
|---|---|
| Bound each template function separately. | Each new function needs the same review, and combinations of bounded functions stay unbounded. |
| Switch to a budgeted language such as CEL. | It breaks every existing template. |
| Redact raw error text, or keep it as a private cause. | A template can transform a secret past any redaction, and returned errors end up in logs. |
| Publish constant messages only. | Users could not find the failing template or its syntax error, and the details that the design keeps cost no secrecy. |
| Let the renderer return the parser message. | The controller would print text that it did not produce, and a faulty renderer could put anything there. |
| Parse YAML outputs in the controller. | The YAML parser lets aliases expand 12.6 KiB into about 400,000 nodes. In one measurement, one such output cost 134 ms and 119 MiB of allocations, outside every limit. A plain output of 1 MiB cost the controller 23.5 MiB of allocations, against 5.2 MiB when the sandbox program parses it. |
| Send the target into the session and take it back filled. | The sandbox has its own memory, so the object gets copied in and out. In one measurement under a Merge policy, a dense live Manifest of 1 MiB cost 20 MiB of sandbox memory as JSON and 11 MiB in a binary encoding, against none when only values come back. A Secret of 1 MiB cost 7 MiB as JSON and 1 MiB in binary. The binary form also needs a copy of the Secret type in the sandbox program, and a copy drops the fields it does not know. |
| `wasm`: compile the Kubernetes types into the sandbox program. | In one measurement, the module grew from 8 MB to 32 MB and needed 16 MiB to start, against 6 MiB. Go imports a package and not a type: the Secret type brings 187 packages, among them the HTTP and TLS stack. |
| Let the sandbox program say where a Manifest value goes. | A template that escaped its evaluation could aim at any field. The session copies target and key from the templates that the controller gave it. |
| One plan that runs every step in one call. | The plan would have to describe the controller's own steps: key conversion, decoding, the decision to delete or retain. Every new controller step would change the sandbox program, and the provider data would have to come back. |
| `wasm`: start a new sandbox for every call. | In one measurement, a call that starts a sandbox took about 6 ms and a call into a running one about 0.3 ms. A PushSecret with three stores and two `dataTo` entries makes 13 calls. |
| `wasm`: reuse a sandbox between objects. | A render could read another object's secrets left in memory. |
| `wasm`: start one sandbox per key. | It multiplies the start cost and the memory by the number of keys. |
| `wasm`: size the memory from the input. | Input size predicts need poorly. 1 MiB of JSON needs less memory than 100 KiB of YAML. |
| A session method, a build function and writers for ConfigMaps alone. | The session evaluates a ConfigMap's templates as it does a Secret's. Typed ConfigMap code would add a method, a build function and writers, and it would refuse the path targets that a ConfigMap accepts today. |
| Keep `merge` rewrites in the controller. | Parsing JSON into Go maps takes many times its size, outside every limit. |
| Evaluate `find.name.regexp` in the session. | Providers evaluate it while they list secrets. Moving it would change 19 call sites in-tree and every out-of-tree provider. |
| Apply the controller's Secret rules and time limit in esoctl. | esoctl writes nothing to a cluster, and its user watches the run and reads the output. |
| One global render function with a renderer registry. | A caller reached it without holding anything. The time budget therefore hid in the context, the limits sat apart from the renderer that enforces them, and tests shared one global renderer. |
| Take a slot for each call. | An object with several rewrites would queue once per rewrite, so the time of its reconcile would depend on other objects. |
| Hold a session while ESO fetches. | One slow provider would block the templates of every other object. |
| Let each writer call a validation function. | A new writer could omit the call and still compile. |
| One universal argument type, writer, options struct or factory. | Most field combinations would be invalid, and routing needs one branch per target anyway. |
| One preparer that also fetches provider data and the existing target. | It ties esoctl to controller concerns. |
| Put create, update or delete intent beside the built object. | It duplicates the controller's lifecycle decision and allows nonsense such as a delete that carries an object. |
| Apply the Kubernetes Secret rules to PushSecret. | Providers do not interpret Kubernetes token types, so the rules would block legitimate pushes without protecting anything. |
| Keep the second evaluation on Manifest targets. | It runs provider data as template code. |
| Treat ConfigMap templates as public. | A ConfigMap is not the spec and can hold anything. |
| Say why an execution failed, for example which key is missing. | Go reports the reason only as free text, with no typed error. That text can quote data, and a missing key reveals which keys the provider returned. |
| Print the position of a failure. | An execution position depends on data. A parse line counts from the start of the template text and sometimes points past the mistake, so it helps little. |
| Keep separate code for `Labels` and `metadata.labels`. | One field would keep two typing and decoding behaviours. |
