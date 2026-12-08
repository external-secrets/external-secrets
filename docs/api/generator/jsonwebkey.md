# JSONWebKey Generator

The JSONWebKey generator creates one asymmetric key pair per run and returns it as JSON Web Key ([RFC 7517](https://www.rfc-editor.org/rfc/rfc7517)), ready for signing JWTs.

## Output Keys and Values

| Key       | Description                                    |
| --------- | ---------------------------------------------- |
| jwk       | the private key as JWK JSON                    |
| publicJwk | the public key of the same pair as JWK JSON    |
| kid       | the key ID                                     |

`kid`, `alg` and `use` are set in both JWKs.

## Parameters

| Parameter | Description                                                                                                                                                      | Default                        | Required |
| --------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------ | -------- |
| alg       | Signing algorithm. It also decides the key: `ES256`, `ES384`, `ES512` create an EC key on P-256, P-384, P-521; `RS256`-`RS512` and `PS256`-`PS512` an RSA key; `EdDSA` an Ed25519 key. | ES256                          | No       |
| keySize   | RSA key size in bits (2048, 3072, 4096). Rejected for other algorithms.                                                                                          | 3072                           | No       |
| kid       | Key ID written into the JWKs, at most 100 characters.                                                                                                                                    | RFC 7638 SHA-256 thumbprint    | No       |
| use       | Intended use of the key. Only `sig` is supported.                                                                                                                | sig                            | No       |

## Example Manifest

ES256 key (default):

```yaml
{% include 'generator-jsonwebkey.yaml' %}
```

RSA key with a custom size:

```yaml
{% include 'generator-jsonwebkey-rsa.yaml' %}
```

## Keeping the Key

The generator creates a new key on every run. To keep a key, use one of these two setups. Without one of them, every refresh replaces the key.

### PushSecret to a provider

A `PushSecret` with `updatePolicy: IfNotExists` writes each entry only if it does not exist in the provider yet, so it never overwrites the key:

```yaml
{% include 'generator-jsonwebkey-pushsecret.yaml' %}
```

The key lives in the provider and survives the deletion of any Kubernetes Secret. Writing `publicJwk` to its own provider secret lets verifiers read only the public key.

!!! warning "A failed first push can leave a mismatched pair"
    The `PushSecret` writes the entries of `data` one after the other, and the generator does not keep the key pair. If the first push writes `jwk` but fails on `publicJwk`, the next reconcile generates a new pair, skips the existing `jwk` and writes the `publicJwk` of the new pair. The provider then holds the private key of one pair and the public key of another, and signatures do not verify. In the same way, when `secretStoreRefs` lists more than one store and the push fails on only some of them, the stores end up with different keys.

    To detect a mismatch, compare the public key fields of the provider secrets: `x` and `y` for EC keys, `n` and `e` for RSA keys, `x` for EdDSA keys must be equal in `jwk` and `publicJwk`, and in every store. With the default `kid`, comparing `kid` is enough, because it is the thumbprint of the key. Check this after any first push that failed.

    To fix a mismatch, delete `jwk` and `publicJwk` in every store. If the provider keeps deleted secrets for recovery, delete them permanently. The `PushSecret` writes a new pair at its next refresh. To push right away, change the `PushSecret`, for example by adding an annotation.

### ExternalSecret with CreatedOnce

An `ExternalSecret` with `refreshPolicy: CreatedOnce` generates the key once into a Kubernetes Secret:

```yaml
{% include 'generator-jsonwebkey-externalsecret.yaml' %}
```

The key lives only in that Kubernetes Secret. Deleting the Secret generates a new key, and two `ExternalSecrets` that reference the same generator get two different keys.

## Key Rotation

Use one generator and one `PushSecret` per key, then build a JWK Set with an `ExternalSecret` template:

```yaml
{% include 'generator-jsonwebkey-jwks-externalsecret.yaml' %}
```

How the signing service picks its key from the set is up to the application. One approach is that the first key in the set signs. Rotating then works like this:

1. Add the new key at the end of the set.
2. Move it to the front once all verifiers have it.
3. Remove the old key after the tokens it signed have expired.

Alternatively, keep the order and add the `kid` of the signing key to the template, for example `activeKid: key-2`, and switch it in step 2.

Verifiers build the same set from the `publicJwk` secrets.

## Public Key

Using `publicJwk` is optional: `jwk` already contains the public part of the key.

## PEM

To get PEM instead of JWK, convert `jwk` with `jwkPrivateKeyPem` and `publicJwk` with `jwkPublicKeyPem` (see [Extract from JWK](../../guides/templating.md#extract-from-jwk)). `jwkPublicKeyPem` needs the public JWK:

```yaml
{% include 'generator-jsonwebkey-pem-example.yaml' %}
```

## Notes

With the `PushSecret` setup, delete `jwk` and `publicJwk` only together. If one of them is missing, the next reconcile writes a new key to it and the pair no longer matches.
