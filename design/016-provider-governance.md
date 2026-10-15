```yaml
---
title: Provider Governance and Lifecycle
version: v1alpha1
authors: Jean-Philippe Evrard
creation-date: 2026-10-15
status: draft
---
```

# Provider Governance and Lifecycle

## Summary

ESO cannot reasonably maintain and test every provider without help from
provider experts. This proposal makes provider responsibility explicit while
keeping ESO accountable for code shipped in its binary.

As of 2026-12, every provider has a `provider-<name>-reviewers` team.

The first step is to ensure each of those teams are populated with at
least one active Provider Representative.

Substantive changes will furthermore require:

1. provider acknowledgement that the backend implementation is correct
2. normal ESO approval that the change meets project security, architecture,
   compatibility, and quality goals.

Our documentation "Provider Stability and Support" becomes the source of truth
for ownership, support, features, flags and will be maintained by the
`provider-<name>-reviewers` team

For our new architecture (when it will exist, we are working on a
generic provider mechanism), the new providers will be external by default.
In this mode, ESO only defines the contract (how to connect to external providers,
what the providers accept/return, ...). ESO does not govern the implementations.

Therefore, this PR suggest a method to work (compatibility testing, public listing)
in the new architecture.

Listing is never an endorsement, security certification, recommendation, or
warranty by ESO, CNCF, or The Linux Foundation.

## Motivation

Provider integrations require backend-specific knowledge of APIs, SDKs,
authentication, service deprecations, and operational constraints. The core team
cannot retain this knowledge for an unlimited number of providers.

Today, provider ownership, runtime maintenance status, CODEOWNERS, tests, and
public documentation can drift. Nearly every implementation declares itself
`Maintained`, but that status is not derived from active ownership, test health,
or dependency maintenance of the providers.

The weekly dependency update tool also currently allows individual provider
module update failures without creating provider-specific accountability.

This proposal combines these precedents:

- **cert-manager:** unlimited in-tree integrations are impractical; define
  responsible reviewers and inactivity rules.
- **CoreDNS:** use integration-specific owners and independent core review; once
  plugins are external, leave their internal governance to their projects.
- **Secrets Store CSI Driver:** determine support through ESO-owned conformance
  tests and remove persistently incompatible providers from the supported set.
- **Cluster API:** publish a provider contract and migration guidance.

### Goals

- Give every provider an active, publicly identified maintained list of representatives.
- Define objective maintenance and support requirements.
- Add a capability to the project to notify representatives of provider-impacting core changes.
- Define gradual inactivity, deprecation, disablement, and removal processes.
- Prepare for independently distributed out-of-tree providers.

### Non-goals

- Define (long term) support requirements from out-of-tree vendors over ESO.
- Requiring vendor employment, accepting meaningless commits, or every optional feature of the provider because they are "supported".
- Automatic promotion from provider reviewers to project-wide roles.
- Explaining how to make out-of-tree providers in this PR (like selecting the future generic provider protocol)
- Replacing ESO's security response or deprecation policies with provider ones.

## Principles

1. ESO remains accountable for code it builds, signs, and ships.
2. Individuals hold roles based on knowledge and contribution, not employment.
3. Stability, maintenance, compatibility are independent.
4. Public status must be objective and auditable.
5. Activity means useful maintenance, not commit frequency.
7. No provider may indefinitely block core or security work.
8. The strictest applicable governance, deprecation, or semantic-versioning
   requirement wins.
9. Representatives may request reasonable extensions or step down without
   penalty.

## Provider Representative

This proposal describes in more details an existing role, that I will call further in this design
document as "**Provider Representative**".
This role maps to an _existing_ role in our CONTRIBUTOR_LADDER (Reviewer, specialty track "Provider"), but
"Reviewer specialty track provider" is a bit long, so I will use "Provider representative".

**Nothing actually changes for the role**.

What we meant here is describing what is _the implicit contract_ we have and expect with our provider representatives.

A representative must be an identifiable individual who (cumulatively):

- follows the Code of Conduct and applicable CLA (because it is a member);
- understands the backend, SDK, or implementation;
- publicly discloses their affiliation;
- accepts this policy;
- is approved through ESO's governance process (this way it will be part of the teams).

Vendor employees are welcome but not required. Companies, organization accounts,
and bots do not satisfy the human representative requirement.

To be supported, a provider needs its own team with at least one provider representative outside
the usual (permanent and ad-interim) maintainers. Two are recommended, especially for stable providers.

ESO-owned reference providers such as `fake`, `crd`, `kubernetes` also have dedicated teams.
They are maintained _solely_ by (permanent and ad-interim) maintainers by default.

Representatives:

- review backend behavior, SDK use, authentication, and terminology;
- triage provider bugs and dependency updates;
- maintain provider related documentation, including capabilities and known limitations;
- respond to provider-impact notices;
- participate in our six-month health reviews (documented further).

They may record provider acknowledgement and receive scoped triage permissions.
The role alone grants no project-wide `/lgtm`, merge, release, security, or CNCF
representation authority.

However, this grants an **accelerated way to merge provider changes**!
As most large changes require 2 reviews (excluding one from the commit writer),
if the author has a provider maintainer approving the change, it means the only
vote remaining is one of the maintainers. It speeds up quite a lot!

In other words, providers and ESO maintainers work in tandem:

- The **provider representative** gives opinion about whether changes
  are correct for the backend API, SDK, authentication model,
  and terminology (share domain expertise)
- The **ESO reviewers** give their opinion about overall security
  and alignment with ESO architecture, compatibility, shared practices,
  tests, and project direction (share project expertise).

Sustained provider work counts toward the normal Contributor Ladder. Promotion
to general Reviewer or Maintainer is optional and not automatic.

A representative becomes inactive after stepping down, losing role
requirements, or completing no qualifying activity for six months and failing
to answer a 30-day activity check. Qualifying activity includes reviews,
triage, dependency decisions, documentation, testing, impact acknowledgement,
and health attestation.

Providers representatives may not:

- Update their group members autonomously (this is a maintainer duty).

Provider team (`provider-<name>-reviewers`) therefore contains:

- ad-interim and permanent maintainers (for ownership management)
- provider representatives

## Provider Registry, documentation, and identification of provider representatives

We currently hold two places for representatives of a provider:

- The "Stablity and Support" page of our documentation holds a _single name_ near each provider
- The `provider-<name>-reviewers` team may contain more names.

In the future, a (machine-readable) registry (text file) will exist in our project
current active branch to record provider's metadata.

The text file records, per provider family:

- identifier (codename), full name;
- documentation location (page location in tree);
- code location (in-tree folder location for current architecture, url of provider source for new generation architecture);
- provider representatives list;
- Maintenance status (Maintained, Unmaintained, Deprecated);
- Introduction date;
- Compatibility with current version (by default Supported in v1, unless provider is explicitly Unmaintained/Deprecated);
- Capabilities, unsupported features, flags, and feature gates;
- known limitations;
- deprecation and removal dates where applicable.

This will serve as _unique source of truth_ for provider metadata.

This means the following changes:

1. Creation of such file;
2. Writing a _documentation generator_  who will output a note on top of
   each provider's page (containing the metadata like the contact persons for the provider)
3. Writing a _maintainer tool_ to manage the `provider-<name>-reviewers` team using github api,
   and adjusting the CODEOWNERS lines if necessary.
4. Adapting the  "Stability and support" page to remove the name next to each provider and
   add a disclaimer like the following:

> Listing identifies an integration known to work, or to have worked, with ESO.
> It is not endorsement by ESO, CNCF, or The Linux Foundation. Support status
> only describes compliance with ESO's published requirements: it is not a
> security certification, commercial recommendation, or warranty.

On a PR or an issue, people can directly reach `provider-<name>-reviewers`,
without the need of individual pings.

## What does "maintained" mean for our users: The user-facing expectations

While the code is not provided with any guarantees whatsoever, the term
**Maintained** provider encompasses the following:

1. it has a team with at least an active representative;
2. its published documentation for status is up-to-date;
3. its tests in ESO codebase pass or have an approved temporary
   exception;
4. its capabilities and limitations are accurate;
5. its SDK and upstream API are supported and acceptably secure;
6. dependency updates and provider-impact PRs are managed by its representatives;
7. its health review was successful in the last 6 months.

Lack of recent code changes does not impact the _maintained_ state of
a provider.

## What does "maintained" mean for the core team: The ESO maintainer team expectations

The maintainer team expects the provider to:

- implement our expected interfaces, for example the complete `SecretsClient`;
- declare current capabilities;
- respect our policy for contributions;
- respect our code expectations (error/context/timeout management/);
- credential and namespace-boundary validation;
- use standard secret, service-account, CA, metadata, and metrics helpers;
- provide documentation of features and behaviour;
- provide unit and conformance tests, ideally isolated e2e tests;
- maintain codebase, especially upon changes of upstream SDKs or ESO core.

TODO CONTINUE FROM HERE.

### The specific case of dependency updates

ESO bumps the dependencies of ALL its modules weekly.

In our current architecture as of december 2026,
the providers in our codebase are expected to help on this duty.
When a failure of the dependency update is attributed to a provider failure,
ESO maintainer team will create an issue requesting the provider team to
provide a solution. Representatives have a 30 calendar days period to fix
the issue by merging, replacing, postponing the dependency update
with a reason and review date.

In other words, providers can request to "freeze" (=exempt from weekly bump)
their required SDKs. Yet, this is *not recommended* by the ESO maintenance team.
Any issue caused by freezing is treated like issues when bumping:
Representatives have 30 calendar days to fix the issue.

Those 30 calendar days deadline is **NOT** valid for security issues.
Those remain controlled by the security process.

Failure to reply in the 30 calendar days results in a transition from the 
provider to its "Unmaintained" state (see below).

## The specific case of ESO breaking changes or new interfaces

Any change to shared interfaces, helpers, authentication, metrics, errors, or
controller behavior will be labelled with impacted providers if possible, and
the review will be requested to the provider-<name>-reviewers.

ESO will highlight:
- mandatory, optional, or informational impact;
- compatibility and user impact;
- migration instructions and, where practical, a reference implementation;
- common tests;
- target release and dates; and
- the owner of repository-wide migration work.

An issue _may_ be created to highlight the change.
Upon merge or issue creation, a response windows is started, measuring
provider acknowledgement.

We expect the provider to respond within 30 calendar days (for routine requests) or
within 10 calendar days (for release impacting requests). Again, security
issues are following our security policy in terms of timing.

## The duty from ESO maintenance team: A regular audit

An automated health review runs at least every six months and checks ownership,
tests, dependencies, advisories, upstream deprecations, docs, features, flags,
and significant bugs. One dashboard or tracking issue should cover all
providers and avoid repetitive issues when checks are green.

## New Provider Admission

Until the version 2 generic provider mechanism is production ready, a new
provider may be accepted in-tree only when it:

- demonstrates user demand and useful functionality distinct from existing
  providers;
- has a dedicated team, at least one Provider Representative, and an ESO
  sponsor before merge;
- has complete registry metadata, documentation, capabilities, flags, known
  limitations, and SDK support information;
- complies with the provider contract and includes unit and conformance tests;
- includes required E2E coverage or an approved plan and deadline for it;
- covers implementation, API, registration, docs, snippets, and tests in its
  ownership scope; and
- is approved by an ESO reviewer unaffiliated with the submitting organization.

ESO may decline an integration whose security, architectural, testing,
or long-term maintenance cost is unreasonable.

Once the generic provider mechanism is production ready, new providers are
external by default as described in [Version 2 External
Providers](#version-2-external-providers). An in-tree exception then requires a
separate design proposal.

## The impact of not respecting expectations

A provider enters "Unmaintained" state when it has no representative, misses two
different deadlines, has required tests broken for 30 days, uses unsupported
SDK/API versions, misses its health review after the 30-day reminder,
or materially misrepresents support.

The lack of maintenance is documented in the support matrix with the
deprecation date. Upon editing the support matrix, the ESO maintainers will
also add warnings for their users.
Warnings appear in admission responses, Kubernetes events, release notes,
documentation, controller logs, and the provider directory.

ESO provider will be disable after 3 months of deprecation.
A disabled provider:

- makes no backend calls;
- creates, updates, or deletes no target data;
- reports a clear resource condition and event;
- rejects new uses where safely distinguishable; and
- links users to migration instructions.

Existing synchronized Secrets remain unchanged and may become stale; ESO does
not silently delete them. The technical disablement mechanism requires a
separate implementation design.

If no change happens to make the provider more maintained,
Providers' code will be purged 6 months after deprecation date if no support
progress was made. This will be joined by a release notes and a major bump
of ESO version.

### Restoring to "Maintained" state

Support can be restored after ownership, health, tests, registry data, and ESO
review are restored. Reversing deprecation or disablement additionally requires
a governance decision.

## Drawbacks

The health reviews and pings add administration for the ESO team.
Public status downgrades may impact user perception.

These costs are preferable to claiming support ESO cannot reasonably provide:
We consider transparency is better than security problems in this project, so
those drawbacks are acceptable.

## Acceptance Criteria

- We have updated our matrix for providers
- We have audited all providers
- We have added provider representatives to all providers (or started their
  deprecation cycle)
- We have added ad-interim maintainers to all the provider-_name_-reviewers
  teams.
- We create an issue to adapt this document for v2's "compliance level".
  The issue will be closed when v2's interface will be made public and its
  e2e conformance test will be described.

## References

- [cert-manager DNS provider policy](https://cert-manager.io/docs/contributing/dns-providers/)
- [cert-manager external issuers](https://cert-manager.io/docs/contributing/external-issuers/)
- [cert-manager governance](https://github.com/cert-manager/community/blob/main/GOVERNANCE.md)
- [CoreDNS governance](https://github.com/coredns/coredns/blob/master/GOVERNANCE.md)
- [CoreDNS plugin ownership](https://github.com/coredns/coredns/blob/master/CODEOWNERS)
- [CoreDNS plugin inclusion guidance](https://github.com/coredns/coredns/blob/master/plugin.md#qualifying-for-main-repo)
- [Secrets Store CSI Driver provider criteria](https://github.com/kubernetes-sigs/secrets-store-csi-driver/blob/main/docs/book/src/providers.md)
- [Cluster API provider contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/overview)
- [Cluster API provider migrations](https://cluster-api.sigs.k8s.io/developer/providers/migrations/overview)
- [ESO governance](../GOVERNANCE.md)
- [ESO Contributor Ladder](../CONTRIBUTOR_LADDER.md)
- [ESO deprecation process](../DEPRECATING.md)
- [ESO provider versioning strategy](007-provider-versioning-strategy.md)
