# Devolutions Server (DVLS)

External Secrets Operator integrates with [Devolutions Server](https://devolutions.net/server/) (DVLS) for secret management.

DVLS is a self-hosted privileged access management solution that provides secure password management, role-based access control, and credential injection for teams and enterprises.

## Authentication

DVLS authentication uses Application ID and Application Secret credentials.

### Creating an Application in DVLS

1. Log into your DVLS web interface
2. Navigate to **Administration > Applications identities**
3. Click **+ (Add)** to create a new application
4. Configure the application with appropriate permissions to access the vaults and entries you need
5. Save the **Application ID** and **Application Secret**

### Creating the Kubernetes Secret

Create a Kubernetes secret containing your DVLS credentials:

```bash
kubectl create secret generic dvls-credentials \
  --from-literal=app-id="your-application-id" \
  --from-literal=app-secret="your-application-secret"
```

### Creating a SecretStore

```yaml
{% include 'dvls-secret-store.yaml' %}
```

| Field | Description |
|-------|-------------|
| `serverUrl` | The URL of your DVLS instance (e.g., `https://dvls.example.com`) |
| `vault` | (Optional) The name or UUID of the vault to fetch secrets from. When omitted, each secret key names its own vault as `<vault>/<entry>`, letting one store serve many vaults. |
| `insecure` | (Optional) Set to `true` to allow plain HTTP connections. **Not recommended for production.** |
| `auth.secretRef.appId` | Reference to the secret containing the Application ID |
| `auth.secretRef.appSecret` | Reference to the secret containing the Application Secret |

**NOTE:** For `ClusterSecretStore`, ensure you specify the `namespace` in the secret references.

## Referencing Secrets

How a key is interpreted depends on whether the store sets `vault`.

### Store with a vault

The vault is configured in the SecretStore's `vault` field (name or UUID), so the key only needs to identify the entry:

| Format | Example |
|--------|---------|
| Entry UUID | `7c9e6679-7425-40de-944b-e07fc1f90ae7` |
| Entry name | `db-credentials` |
| Entry name with folder path | `infrastructure/databases/db-credentials` |
| Folder path with backslashes | `infrastructure\databases\db-credentials` |

### Store without a vault

The first segment of the key names the vault, and the rest identifies the entry exactly as above. This lets a single `ClusterSecretStore` serve every app in the cluster, each pointing at its own vault:

| Format | Example |
|--------|---------|
| Vault name and entry name | `payments/db-credentials` |
| Vault name with folder path | `payments/infrastructure/databases/db-credentials` |
| Vault UUID and entry UUID | `054890f4-.../be3b23b3-...` |

The vault and the entry each accept a name or a UUID.

**UUID-shaped names are reserved.** A segment that parses as a UUID is always treated as an ID, never looked up as a name. So a vault, folder or entry whose name happens to look like a UUID cannot be addressed by that name — use its real UUID instead. For the same reason a folder path cannot start with a UUID-shaped segment: `payments/<uuid-like-folder>/db-credentials` is rejected.

```yaml
{% include 'dvls-cluster-secret-store.yaml' %}
```

A key with no separator is rejected, since there is no vault to fall back to. Empty path segments (`payments//db-credentials`) and a trailing segment after an entry UUID are also rejected.

**Access:** DVLS grants are per vault, so the application identity behind a shared store needs read access to every vault its keys reference. This is the trade-off against a per-app store.

**Cost:** resolving a vault **name** enumerates every vault visible to the identity. The result is cached for the lifetime of one reconciliation, so a key set spanning many vaults costs a single enumeration — but a new client is created per ExternalSecret refresh, so a large fleet on one shared store repeats it per refresh. Use vault UUIDs or a longer `refreshInterval` if that matters.

**Renames:** a vault name is a convenience reference, not a stable identifier. Renaming a vault changes what its old name resolves to. Use UUIDs where that matters.

**Missing vault vs. missing entry:** DVLS addresses an entry as `/vault/{vault}/entry/{entry}`, so a `404` alone cannot say which of the two is gone. The provider confirms the vault before reporting an entry as absent, so a deleted or inaccessible vault surfaces as an error rather than an empty secret. This matters under `deletionPolicy: Delete`, where a secret reported absent is removed from the cluster.

### Folder paths

If an entry is inside a folder, you can include the folder path before the entry name. Both forward slashes (`/`) and backslashes (`\`) are accepted as path separators:

```text
folder/subfolder/entry-name
folder\subfolder\entry-name
```

These examples assume the store sets `vault`. Without it the first segment is read as the vault, so the same entry is `payments/folder/subfolder/entry-name`.

**Note:** When using backslashes in YAML, you must escape them with a double backslash (`\\`):

```yaml
key: "folder\\subfolder\\entry-name"
```

Forward slashes do not need escaping and are recommended for simplicity.

**Important:** Entry and vault names containing forward slashes (`/`) or backslashes (`\`) are not supported with name-based lookups, as those characters are interpreted as separators. Use the UUID instead.

The folder path is **optional**. Without a path, the provider searches across all folders in the vault. If multiple entries share the same name in different folders, you can either specify the folder path or use the entry UUID to disambiguate.

A folder path matches the given folder **and its subfolders**, so it narrows a search rather than pinning an exact folder.

**Name-based lookups** resolve the name to a UUID at runtime via an API call. If multiple credential entries match, an error is returned. For write-heavy scenarios (frequent `PushSecret` operations), prefer UUID references to avoid the extra lookup per operation.

You can find UUIDs in the DVLS web interface by viewing the entry properties.

## Supported Credential Types

DVLS supports multiple credential types. The provider maps each type to specific properties:

| Credential Type | DVLS Entry Type | Available Properties |
|-----------------|-----------------|---------------------|
| **Default** | Credential | `username`, `password`, `domain` |
| **Access Code** | Secret | `password` |
| **API Key** | Credential | `api-id`, `api-key`, `tenant-id` |
| **Azure Service Principal** | Credential | `client-id`, `client-secret`, `tenant-id` |
| **Connection String** | Credential | `connection-string` |
| **Private Key** | Credential | `username`, `password`, `private-key`, `public-key`, `passphrase` |

All entries also include `entry-id` and `entry-name` metadata properties.

**Note:** When no `property` is specified, the `password` field is returned by default.

**Note:** In the DVLS web interface, "Secret" entries appear as a distinct entry type and are mapped to the Access Code credential subtype internally.

## Examples

### Fetching Individual Properties

To fetch specific properties from a credential entry:

```yaml
{% include 'dvls-external-secret.yaml' %}
```

### Using dataFrom to Extract All Fields

When using `dataFrom.extract`, all available properties from the credential entry will be synced to the Kubernetes secret.

## Push Secrets

The DVLS provider supports pushing secrets back to DVLS:

```yaml
{% include 'dvls-push-secret.yaml' %}
```

**Note:** Push writes one field of the entry the `remoteKey` addresses: the one its `property` names, or the password when it names none. If that entry does not exist it is created as a `Credential/Default` entry holding only that field; with only the password set, an `ExternalSecret` that sets no `property` reads it back as `password`. A `remoteKey` written as a UUID names one specific existing entry and is never created, and neither is one whose entry name or any folder in its path is a UUID: such a key is refused rather than turned into a folder named after an id. On a store without `vault`, the entry is created in the vault the key's first segment names, so `payments/prod/db-password` creates `prod\db-password` in `payments`. The vault itself must already exist, and a `<vault-uuid>/<entry-uuid>` key still names one existing entry, so a push to a missing one keeps failing as before.

**Note:** A `remoteKey` may name folders, as in `prod/db/postgres-password`. DVLS keeps folders as entries of their own, so any level of that path the vault does not hold yet is created before the entry is, from the root down. Existing folders are reused; only the missing levels are added. A misspelled path therefore leaves the folders it named behind: `deletionPolicy` removes the entry a `PushSecret` created but never its folders, so they have to be cleaned up in DVLS by hand.

**Note:** Creating an entry or a folder needs the application identity to hold **Add** permission on the target folder. Without it a push to a remote key the vault does not have fails with a permission error from the server, while pushes to entries that already exist keep working.

**Note:** Looking an entry up and creating it are two separate calls, so two `PushSecret`s that push to the same missing `remoteKey` at the same moment can both create it. The key then matches two entries and fails with `found 2 credential entries` until one of them is deleted in DVLS. The items of one `PushSecret` are pushed one after another and never race, and neither do separate `PushSecret`s while the controller runs a single worker (`--concurrent=1`, the default). With more workers, push each new `remoteKey` from a single `PushSecret`.

### Pushing a Username and Password

A push that sets `property` to `username`, `password` or `domain` writes that field of a `Credential/Default` entry, and a missing entry is created as one. To store a username and a password together, push each as its own item to the same `remoteKey`:

```yaml
{% include 'dvls-push-secret-username-password.yaml' %}
```

- Only the named field changes; the entry's other fields keep their values. An update sends only that field, so items that push different fields of one entry do not undo each other, even with more than one worker.
- With `updatePolicy: IfNotExists`, each field is checked on its own, so a field the entry does not hold yet is still written after another item has created the entry. An item that sets no `property` checks the password, so it can share a `remoteKey` with items that name the username or domain.
- `deletionPolicy: Delete` clears only the fields the `PushSecret` pushed, the password for an item that sets no `property`, and deletes the entry once none are left. On an entry of another subtype, an item that sets no `property` deletes the whole entry, as it always has. That deletes the whole entry, its notes and history included, even when the `PushSecret` did not create it, so use it only on entries the `PushSecret` owns.
- `username` and `domain` exist only on `Credential/Default` entries: pushing them to an entry of another subtype fails rather than overwriting its password. Any other `property` is refused on push. Older versions ignored the property and wrote the value to the password, so on delete any other `property` counts as the password: a `PushSecret` written for an older version can still be deleted, and removes the password it pushed. The same holds for `username` and `domain` on an entry of another subtype, since such an entry has neither. On a `Credential/Default` entry, an item that an older version pushed as `username` or `domain` cannot be told apart from a current one, so deleting it clears that field and leaves the password it wrote; remove that password in DVLS by hand if no other item pushes it.

## Client Cache

By default, the provider logs in to DVLS on every reconciliation, and each login opens a new session on the server. With many ExternalSecrets or short refresh intervals, this can create a large number of sessions.

Set `--enable-dvls-client-cache` on the controller to reuse sessions. Stores that point to the same server with the same application credentials share one session, whatever their kind or namespace. A new session is opened when the credentials change, and a session is renewed automatically when it expires on the server. Each operation on a cached session is abandoned after one minute, all its pages included, and the login that opens a session after 30 seconds. An operation that waits for another one to renew an expired session can take up to two minutes. Store validation sends an authenticated request, renewing the session if it expired, and gives up within the same limits, so a store stops being ready when DVLS is unreachable or rejects the application credentials. Use `--dvls-client-cache-size` to bound the number of cached sessions (default: `1024`).

The application credentials are only sent when a session is opened or renewed. Between two logins, whether a disabled application or a changed secret takes effect on the controller depends on how DVLS handles the sessions that are already open. Once the session is gone, the next store validation fails.

With the Helm chart:

```yaml
extraArgs:
  enable-dvls-client-cache: true
```

To turn the cache off, remove the key: the chart renders `false` as the bare flag, which enables it.

## Limitations

- **GetAllSecrets**: The `find` operation for discovering secrets is not currently supported
- **Custom CA Certificates**: Custom TLS certificates for self-signed DVLS instances are not yet supported. Use the `SSL_CERT_FILE` environment variable as a workaround
- **Certificate entries**: Certificate entry types (`Document/Certificate`) are not currently supported. Only Credential entries are supported

## Troubleshooting

### Authentication Errors

If you receive authentication errors:

1. Verify the Application ID and Secret are correct
2. Ensure the application has the necessary permissions in DVLS
3. Check that the DVLS server URL is accessible from your Kubernetes cluster

### Entry Not Found

If an entry cannot be found:

1. Verify the vault and entry references are correct (UUID or name)
2. Ensure the application has at least read access to the vault
3. Check that the entry exists and is a Credential or Secret type entry
4. Ensure the application has at least read, view password, and connect (execute) permissions on the entry

### Multiple Entries Found

If you receive a "multiple entries found" error when using name-based references, it means more than one credential entry shares the same name in the vault. Use the entry UUID instead of the name to target the correct entry.
