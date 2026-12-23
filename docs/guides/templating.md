# Advanced Templating v2

With External Secrets Operator you can transform the data from the external secret provider before it is stored as `Kind=Secret`. You can do this with the `Spec.Target.Template`.

Each data value is interpreted as a [Go template](https://golang.org/pkg/text/template/). Please note that referencing a non-existing key in the template will raise an error, instead of being suppressed.

Rendered template values (including key rewrites) must be smaller than 1 MiB; rendering fails rather than truncating oversized values. Functions that can generate large values, such as `until`, `untilStep`, `seq`, `repeat`, `join`, `randAlpha`, `randAlphaNum`, `randBytes`, `randAscii`, `randNumeric`, `(n)indent`, and `replace`, also reject oversized arguments before allocating. Sequences are limited to endpoints within ±10,000. The complete Secret can have a lower effective size limit due to metadata and encoding overhead.

When ESO reads a rendered value as YAML, the limit also applies to what the YAML aliases of that value expand to. This is the case for a `literal`, for an item with `templateAs: KeysAndValues`, and for a value that goes to a path of a ConfigMap or a custom resource.

All the values that the templates of one object render must together stay below 3 MiB, the largest write that the Kubernetes API accepts by default.

!!! note

    Consider using camelcase when defining  **.'spec.data.secretkey'**, example: serviceAccountToken

    If your secret keys contain **`-` (dashes)**, you will need to reference them using **`index`** </br>
    Example: **`{% raw %}{{ index .data "service-account-token" }}{% endraw %}`**

## Helm

When installing ExternalSecrets via `helm`, the template must be escaped so that `helm` will not try to render it. The most straightforward way to accomplish this would be to use backticks ([raw string constants](https://pkg.go.dev/text/template#hdr-Examples)):

```yaml
{% include 'helm-template-v2-escape-sequence.yaml' %}
```

## Examples

You can use templates to inject your secrets into a configuration file that you mount into your pod:

```yaml
{% include 'multiline-template-v2-external-secret.yaml' %}
```

Another example with two keys in the same secret:

```yaml
{% include 'multikey-template-v2-external-secret.yaml' %}
```

### MergePolicy

By default, the templating mechanism will not use any information available from the original `data` and `dataFrom` queries to the provider, and only keep the templated information. It is possible to change this behavior through the use of the `mergePolicy` field. `mergePolicy` currently accepts two values: `Replace` (the default) and `Merge`. When using `Merge`, `data` and `dataFrom` keys will also be embedded into the templated secret, having lower priority than the template outcome. See the example for more information:

```yaml
{% include 'merge-template-v2-external-secret.yaml' %}
```

### TemplateFrom

You do not have to define your templates inline in an ExternalSecret but you can pull `ConfigMaps` or other Secrets that contain a template. Consider the following example:

```yaml
{% include 'template-v2-from-secret.yaml' %}
```

`TemplateFrom` also gives you the ability to Target your template to the Secret's Annotations, Labels or the Data block. It also allows you to render the templated information as `Values` or as `KeysAndValues` through the `templateAs` configuration:

```yaml
{% include 'template-v2-scope-and-target.yaml' %}
```

Lastly, `TemplateFrom` also supports adding `Literal` blocks for quick templating. These `Literal` blocks differ from `Template.Data` as they are rendered as a `key:value` pair (while the `Template.Data`, you can only template the value).

#### ValuesDecodingStrategy example

`TemplateFrom` entries can also decode rendered values with `ValuesDecodingStrategy`. This is useful when the template selects Base64-encoded values from structured provider data and the final Kubernetes Secret must contain the decoded bytes.

For example, imagine several remote secrets matched by `dataFrom.find` contain JSON values like this:

```json
{
  "cert": "LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCg==",
  "description": "certificate encoded as base64"
}
```

And let's imagine an ExternalSecret definition as this one:

```yaml
{% raw %}
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: nginx-certs
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: ClusterSecretStore
    name: aws-secretsmanager
  dataFrom:
  - find:
      name:
        regexp: ^productA/nginx/.*
    rewrite:
    - regexp:
        source: ^productA/nginx/(.*)
        target: $1
  target:
    name: nginx-certs
    template:
      engineVersion: v2
      templateFrom:
      - literal: |-
          {{- range $key, $val := . }}
          {{- $json := $val | fromJson }}
          {{ $key }}: {{ $json.cert }}
          {{- end }}
{% endraw %}
```
Without `templateFrom[0].ValuesDecodingStrategy`, the template will select the `cert` property, and get the base64 text. The resulting Kubernetes Secret value will be stored as Base64 text.

Alternatively, you can use the `templateFrom[0].valuesDecodingStrategy: Base64` as following:

```yaml
{% raw %}
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: nginx-certs
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: ClusterSecretStore
    name: aws-secretsmanager
  dataFrom:
  - find:
      name:
        regexp: ^productA/nginx/.*
    rewrite:
    - regexp:
        source: ^productA/nginx/(.*)
        target: $1
  target:
    name: nginx-certs
    template:
      engineVersion: v2
      templateFrom:
      - valuesDecodingStrategy: Base64
        literal: |-
          {{- range $key, $val := . }}
          {{- $json := $val | fromJson }}
          {{ $key }}: {{ $json.cert }}
          {{- end }}
{% endraw %}
```

This way, the template still renders safe Base64 text internally.
ESO then decodes the value and writes the decoded bytes in the Kubernetes Secret's data.
Only rendered values are decoded; rendered keys are left unchanged.

In other words, use `valuesDecodingStrategy` to `None` when values are not encoded, and our usual strategies like `Base64`, `Base64URL` (or even `Auto`) when values may be either Base64/Base64URL encoded.

!!! note

    This is safer for binary data than decoding inside the template with `{% raw %}{{ $json.cert | b64dec }}{% endraw %}`, because `b64dec` injects raw bytes into the intermediate rendered YAML.

#### htpasswd example

See an example, how to produce a `htpasswd` file that can be used by an ingress-controller (for example: https://kubernetes.github.io/ingress-nginx/examples/auth/basic/) where the contents of the `htpasswd` file needs to be presented via the `auth` key. We use the `htpasswd` function to create a `bcrypted` hash of the password.

Suppose you have multiple key-value pairs within your provider secret like

```json
{
  "user1": "password1",
  "user2": "password2",
  ...
}
```

You may either pass `bcrypt`, to use that hashing algorithm, or `sha`, to use the `SHA-1` hashing algorithm, as an argument. `bcrypt` is considered more secure, but some applications may not support it.

```yaml
{% include 'template-v2-literal-example.yaml' %}
```

### Extract Keys and Certificates from PKCS#12 Archive

You can use pre-defined functions to extract data from your secrets. Here: extract keys and certificates from a PKCS#12 archive and store it as PEM.

```yaml
{% include 'pkcs12-template-v2-external-secret.yaml' %}
```

### Extract from JWK

You can extract the public or private key parts of a JWK and use them as [PKCS#8](https://pkg.go.dev/crypto/x509#ParsePKCS8PrivateKey) private key or PEM-encoded [PKIX](https://pkg.go.dev/crypto/x509#MarshalPKIXPublicKey) public key.

A JWK looks similar to this:

```json
{
  "kty": "RSA",
  "kid": "cc34c0a0-bd5a-4a3c-a50d-a2a7db7643df",
  "use": "sig",
  "n": "pjdss...",
  "e": "AQAB"
  // ...
}
```

And what you want may be a PEM-encoded public or private key portion of it. Take a look at this example on how to transform it into the desired format:

```yaml
{% include 'jwk-template-v2-external-secret.yaml' %}
```

### Filter PEM blocks

Consider you have a secret that contains both a certificate and a private key encoded in PEM format and it is your goal to use only the certificate from that secret.

```
-----BEGIN PRIVATE KEY-----
MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQCvxGZOW4IXvGlh
 . . .
m8JCpbJXDfSSVxKHgK1Siw4K6pnTsIA2e/Z+Ha2fvtocERjq7VQMAJFaIZSTKo9Q
JwwY+vj0yxWjyzHUzZB33tg=
-----END PRIVATE KEY-----
-----BEGIN CERTIFICATE-----
MIIDMDCCAhigAwIBAgIQabPaXuZCQaCg+eQAVptGGDANBgkqhkiG9w0BAQsFADAV
 . . .
NtFUGA95RGN9s+pl6XY0YARPHf5O76ErC1OZtDTR5RdyQfcM+94gYZsexsXl0aQO
9YD3Wg==
-----END CERTIFICATE-----

```

You can achieve that by using the `filterPEM` function to extract a specific type of PEM block from that secret. If multiple blocks of that type (here: `CERTIFICATE`) exist, all of them are returned in the order specified. To extract a specific type of PEM block, pass the type as a string argument to the filterPEM function. Take a look at this example of how to transform a secret which contains a private key and a certificate into the desired format:

```yaml
{% include 'filterpem-template-v2-external-secret.yaml' %}
```

In case you have a secret that contains a (partial) certificate chain you can extract the `leaf`, `intermediate` or `root` certificate(s) using the `filterCertChain` function. See the following example on how to use the `filterPEM` and `filterCertChain` functions together to split the certificate chain into a `tls.crt` part only containing the leaf certificate and a `ca.crt` part with all the intermediate certificates.

```yaml
{% include 'filtercertchain-template-v2-external-secret.yaml' %}
```

### Extract Subject Alternative Names (SANs) from Certificate

You can use the `certSANs` function to extract Subject Alternative Names from a PEM-encoded certificate. It returns a list of all SANs including DNS names, IP addresses, email addresses, and URIs. This is useful when you need to know which domains or IPs a certificate covers.

You can combine `certSANs` with `filterPEM` and `filterCertChain` to first extract the leaf certificate from a chain and then get its SANs:

```yaml
{% include 'certsans-template-v2-external-secret.yaml' %}
```

### RSA Decryption Data From Provider

When a provider returns RSA-encrypted values, you can decrypt them directly in the template using the `rsaDecrypt` functions (engine v2).
`rsaDecrypt` performs decryption with the private key passed through the pipeline: `<privateKeyPEM | rsaDecrypt "<SCHEME>" "<HASH>" <ciphertext> >`. `SCHEME` and `HASH` are strings (for example, `"RSA-OAEP"` and `"SHA1"`). The third argument must be the ciphertext in binary form.

Base64 handling: providers often return ciphertext as Base64. You can either:

- decode in the template with `b64dec` (for example: `(.password_encrypted_base64 | b64dec)`), or
- set `decodingStrategy: Base64` on the corresponding `spec.data.remoteRef` so the template receives binary data.

Prerequisites

- `spec.target.template.engineVersion: v2`.
- A valid RSA private key in PEM format without passphrase (from another reference in the same ExternalSecret).
- Ciphertext must match the key pair and the chosen algorithm/hash.

Full example:

```yaml
{% include 'rsadecrypt-template-v2-external-secret.yaml' %}
```

Useful variations (included as comments in the example):

- Base64 decode in the template with `b64dec` or via `decodingStrategy: Base64` on `spec.data`.
- Use a private key available in the same ExternalSecret (for example: `( .private_key | rsaDecrypt ... )`).

Error notes

- Referencing a missing key in the template will fail rendering.
- If key/algorithm/hash do not match the ciphertext, decryption will fail and reconciliation will retry.

## Templating with PushSecret

`PushSecret` templating is much like `ExternalSecrets` templating. In-fact under the hood, it's using the same data structure.
Which means, anything described in the above should be possible with push secret as well resulting in a templated secret
created at the provider.

```yaml
{% include 'template-v2-push-secret.yaml' %}
```

## Renderers

The controller evaluates three things that a spec can contain: templates, `rewrite` entries, and the key filters of a PushSecret. A renderer decides where that evaluation runs. The controller flag `--template-renderer` selects it.

| Renderer | Where it evaluates | What it enforces |
|---|---|---|
| `wasm` (default) | In a WebAssembly sandbox inside the controller process. Each evaluation gets its own sandbox, which is destroyed afterwards. | It stops the evaluation at the time limit, even in the middle of a template, and it limits its memory. The sandbox has no network and no file system. |
| `inline` | In the controller itself. | It checks the time limit between two templates. It cannot stop a template that is running, and it cannot limit the memory a template uses. |

!!! warning

    With `inline`, anyone who can create an ExternalSecret or a PushSecret can write a template that takes far more time or memory than the limits allow, until the controller stops. Choose `inline` only if you trust everyone who can create these objects.

One evaluation is:

- the rewrites and the templates of one ExternalSecret;
- the templates of one source Secret of a PushSecret, with the key filters and the rewrites of all its stores.

Three flags set the limits:

| Flag | Default | What it limits |
|---|---|---|
| `--template-render-timeout` | `10s` | The time of one evaluation. With `wasm`, the time an evaluation waits for its turn does not count. Zero disables the limit. |
| `--template-max-concurrent-renders` | `2` | The number of evaluations that `wasm` runs at the same time. `inline` ignores it. |
| `--template-render-memory` | `64` | The most memory that one `wasm` sandbox can take, in MiB, from 16 to 4096. `inline` ignores it. |

A sandbox takes memory as its object needs it: 10 to 15 MiB for most objects, and never more than `--template-render-memory`. All sandboxes together take at most `--template-max-concurrent-renders` × `--template-render-memory`, which is 128 MiB with the defaults. The controller needs more than that sum: while a sandbox grows, the controller holds its old and its new memory for a moment, and it frees the memory of a finished sandbox only at its next garbage collection. The measurements below say how much.

The ExternalSecret and the PushSecret controllers each run `--concurrent` workers, and a worker evaluates one object at a time. The default of `2` fits the default `--concurrent` of `1`. If you raise `--concurrent`, the workers wait for each other until you also raise `--template-max-concurrent-renders`, up to twice `--concurrent`. The flag does not follow `--concurrent` on its own, because it also sets how much memory the evaluations can take together.

Every template renders the same on both renderers, with these exceptions for `wasm`:

- **It is slower.** Every evaluation starts a sandbox, and WebAssembly runs slower than the controller's own code. On architectures other than amd64 and arm64 it is much slower, because the sandbox program is interpreted there.
- **It takes time and memory at start.** The controller compiles the sandbox program before it starts to reconcile, and the compiled program stays in its memory.
- **A large input can reach the memory limit.** A sandbox receives all the data of its object. Parsing a large YAML or JSON document, for example with `fromYaml` or `fromJson`, takes many times its size. The evaluation then fails with `evaluation exceeded its memory limit (--template-render-memory)`.
- **The local time zone comes from the `TZ` variable only.** The sandbox cannot read `/etc/localtime`. A controller without `TZ` renders local times in UTC.

These numbers come from `make bench.template` on one desktop processor (AMD Ryzen AI 9 HX 370, amd64). Yours will differ, and a CPU limit on the controller makes every time longer:

| What | `wasm` | `inline` |
|---|---|---|
| Start of the controller | About 3 s longer. The controller takes about 200 MiB more while it starts, and keeps 80 to 100 MiB of it. | No change. |
| An object with 1 template | 19 ms, 9.5 MiB in its sandbox | 0.04 ms |
| An object with 400 templates | 66 ms, 11.5 MiB | 0.8 ms |
| An object with 1 MiB of provider data | 113 ms, 13 MiB | 0.1 ms |
| An object with 16 MiB of provider data | 1.4 s, 53 MiB | 1.4 ms |
| `fromYaml` on a value of 1 MiB | 2.5 s, 39.5 MiB | 29 ms |
| Two workers that evaluate objects of 100 templates without a pause | The controller takes up to 300 MiB more than before it started the renderer. | |

Earlier versions of ESO evaluated the way `inline` does. Before you upgrade from one of them:

1. If the controller has a memory limit, raise it by about 300 MiB, and by more if you raise `--template-max-concurrent-renders` or `--template-render-memory`.
2. If a liveness or a startup probe watches the controller, check that it allows for the longer start.
3. After the upgrade, look for objects whose condition says `evaluation exceeded its memory limit` or `evaluation exceeded its time budget`, and raise the flag that the message names.

To evaluate the way earlier versions did, set `--template-renderer=inline`. With Helm:

```yaml
extraArgs:
  template-renderer: inline
```

When an evaluation fails, the status condition and the Event name the reason, for example `template execution failed` or `evaluation exceeded its time budget (--template-render-timeout)`. They do not show the template's own error text, because that text can quote secret data.

They also name the template that failed by its place in the spec. When that template is written in the spec and does not parse, they add what the parser said:

```
could not render template: template parsing failed at spec.target.template.data["config.yaml"]: function "foo" not defined
```

A rewrite of an ExternalSecret that fails is named the same way:

```
could not render template: regexp rewrite failed at spec.dataFrom[0].rewrite[1]
```

A template that a ConfigMap or a Secret holds gets its place only, for example `spec.target.template.templateFrom[0].configMap.items[1]`. So does every template that parses and then fails.

## Helper functions

!!! info inline end

    Note: we removed `env`, `expandenv`, `getHostByName`, and `fail` from sprig functions for security reasons. Templates should use supported helpers and report failures through reconciliation diagnostics.

We provide a couple of convenience functions that help you transform your secrets. This is useful when dealing with PKCS#12 archives or JSON Web Keys (JWK).

In addition to that you can use over 200+ [sprig functions](http://masterminds.github.io/sprig/). If you feel a function is missing or might be valuable feel free to open an issue and submit a [pull request](../contributing/process.md#submitting-a-pull-request).

<br/>

| Function         | Description                                                                                                                                                                                                                  |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| pkcs12key        | Extracts all private keys from a PKCS#12 archive and encodes them in **PKCS#8 PEM** format.                                                                                                                                  |
| pkcs12keyPass    | Same as `pkcs12key`. Uses the provided password to decrypt the PKCS#12 archive.                                                                                                                                              |
| pkcs12cert       | Extracts all certificates from a PKCS#12 archive and orders them if possible. If disjunct or multiple leaf certs are provided they are returned as-is. <br/> Sort order: `leaf / intermediate(s) / root`.                    |
| pkcs12certPass   | Same as `pkcs12cert`. Uses the provided password to decrypt the PKCS#12 archive.                                                                                                                                             |
| pemToPkcs12      | Takes a PEM encoded certificate and key and creates a base64 encoded PKCS#12 archive.                                                                                                                                         |
| pemToPkcs12Pass  | Same as `pemToPkcs12`. Uses the provided password to encrypt the PKCS#12 archive.                                                                                                                                            |
| fullPemToPkcs12      | Takes a PEM encoded certificates chain and key and creates a base64 encoded PKCS#12 archive.                                                                                                                                         |
| fullPemToPkcs12Pass  | Same as `fullPemToPkcs12`. Uses the provided password to encrypt the PKCS#12 archive.                                                                                                                                            |
| pemTruststoreToPKCS12    | Takes a PEM encoded certificates and creates a base64 encoded PKCS#12 archive.                                                                                                                                         |
| pemTruststoreToPKCS12Pass| Same as `pemTruststoreToPKCS12`. Uses the provided password to encrypt the PKCS#12 archive.                                                                                                                                            |
| filterPEM        | Filters PEM blocks with a specific type from a list of PEM blocks.                                                                                                                                                           |
| filterCertChain  | Filters PEM block(s) with a specific certificate type (`leaf`, `intermediate` or `root`)  from a certificate chain of PEM blocks (PEM blocks with type `CERTIFICATE`). |
| certSANs         | Extracts Subject Alternative Names (SANs) from a PEM-encoded certificate and returns them as a list of strings. Includes DNS names, IP addresses, email addresses, and URIs. |
| jwkPublicKeyPem  | Takes an json-serialized JWK and returns an PEM block of type `PUBLIC KEY` that contains the public key. [See here](https://golang.org/pkg/crypto/x509/#MarshalPKIXPublicKey) for details.                                   |
| jwkPrivateKeyPem | Takes an json-serialized JWK as `string` and returns an PEM block of type `PRIVATE KEY` that contains the private key in PKCS #8 format. [See here](https://golang.org/pkg/crypto/x509/#MarshalPKCS8PrivateKey) for details. |
| rsaDecrypt | Decrypts RSA ciphertext using a PEM private key. Usage: ``<rsaDecrypt "SCHEME" "HASH" ciphertext privateKeyPEM>`` or ``<privateKeyPEM \| rsaDecrypt "SCHEME" "HASH" ciphertext>``. **SCHEME**: supported values are `"None"` and `"RSA-OAEP"`. **HASH**: supported values are `"SHA1"` and `"SHA256"`. **Ciphertext** must be binary — use `b64dec` or `decodingStrategy: Base64` to convert Base64 payloads. |
| toYaml           | Takes an interface, marshals it to yaml. It returns a string, even on marshal error (empty string).                                                                                                                          |
| fromYaml         | Function converts a YAML document into a map[string]any.                                                                                                                                                             |
| hexdec           | decodes hexadecimal values                                                                                                                                                                                                   |

## Migrating from v1

If you are still using `v1alpha1`, You have to opt-in to use the new engine version by specifying `template.engineVersion=v2`:

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: ExternalSecret
metadata:
  name: secret
spec:
  # ...
  target:
    template:
      engineVersion: v2
  # ...
```

The biggest change was that basically all function parameter types were changed from accepting/returning `[]byte` to `string`. This is relevant for you because now you don't need to specify `toString` all the time at the end of a template pipeline.

```yaml
{% raw %}
apiVersion: external-secrets.io/v1alpha1
kind: ExternalSecret
# ...
spec:
  target:
    template:
      engineVersion: v2
      data:
        # this used to be {{ .foobar | toString }}
        egg: "new: {{ .foobar }}"
{% endraw %}
```

##### Functions removed/replaced

- `base64encode` was renamed to `b64enc`.
- `base64decode` was renamed to `b64dec`. Any errors that occur during decoding are silenced.
- `fromJSON` was renamed to `fromJson`. Any errors that occur during unmarshalling are silenced.
- `toJSON` was renamed to `toJson`. Any errors that occur during marshalling are silenced.
- `pkcs12key` and `pkcs12keyPass` encode the PKCS#8 key directly into PEM format. There is no need to call `pemPrivateKey` anymore. Also, these functions do extract all private keys from the PKCS#12 archive not just the first one.
- `pkcs12cert` and `pkcs12certPass` encode the certs directly into PEM format. There is no need to call `pemCertificate` anymore. These functions now **extract all certificates** from the PKCS#12 archive not just the first one.
- `toString` implementation was replaced by the `sprig` implementation and should be api-compatible.
- `toBytes` was removed.
- `pemPrivateKey` was removed. It's now implemented within the `pkcs12*` functions.
- `pemCertificate` was removed. It's now implemented within the `pkcs12*` functions.
