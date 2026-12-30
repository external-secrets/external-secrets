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

## TL;DR

This proposal makes provider responsibility explicit while
keeping ESO accountable for code shipped in its binary.

0. Make sure all provider reviewer teams are correctly populated;
1. Add a provider registry file;
2. Generate doc from it;
3. Audit it every 6 months based on rules defined in this document.

## Context and motivation

Provider integrations require backend-specific knowledge of APIs, SDKs,
authentication, service deprecations, and operational constraints. The core team
cannot retain this knowledge for a growing number of providers.

In other words: ESO cannot reasonably maintain and test every provider
without help from provider experts.
As of 2026-12, every provider already has a `provider-<name>-reviewers` team
for this purpose.

We never _required_ or _guaranteed_ that those reviewers are active and the teams
are correctly populated.

This governance gap means no point of contact for some providers and
no ownership. This results in some providers starting to rot.

Without proactive checks, users or the contributors discover this lack of
maintenance late or at bad moments.

For example, our weekly dependency update tool failed multiple times due to
individual provider module update failures.
It did not create provider-specific accountability.

The lack of points of contact/ownership also means the maintainers cannot
rely on other specialist to help them merge changes (at least for our
current architecture), and users cannot ping experts either.
This means piling up issues or PRs without bandwidth to analyse them all.

In our new architecture (we are working on an out-of-tree provider
generic provider mechanism), ESO only defines the contract
(how to connect to external providers, what the providers accept/return, ...).
ESO does not govern the implementations. This solves the PR piling up in
another way, but does not cover the proactive check or the overall health
report from the ESO project's perspective.

This means that in the new architecture, people will have to figure out
which out-of-tree provider is valid and secure, tested on their own:
Project would not "list favorites". However, we have a transition
period in which we hold our v1 versions until they are fully phased out.
This means there will be confusions about the state of maintenance.
The project does not want to be linked to confusion about maintenance state.
Therefore ESO needs to carry a list of providers and their metadata
(for example whether they are in-tree or out-of-tree, if they are still
maintained, ...) until everything is moved out-of-tree to known locations
and contract is known.

Next to this, our "Provider Stability and Support" gets outdated as it is only
updated when we think about it in the PRs. This problem will get increasingly
problematic with our new architecture.

Finally, provider ownership, runtime maintenance status, CODEOWNERS, tests, and
public documentation can all drift. This drift as 0 impact.
This design wants to solve the drift and be explicit about its impact.

In other words, we do not want a web page for "Provider Stability and Support" that does not
have actual meaning. We want the status of the provider be explicit and derived
from active ownership/health, including their dependency maintenance.

## What did other projects do?

This proposition combines the learning from the following projects:

* **cert-manager:** considers unlimited in-tree integrations are impractical.
  We follow their lead by moving out-of-tree, defining responsible reviewers and inactivity rules.
* **CoreDNS:** use integration-specific owners and independent core review.
  We follow their lead by adhering to independence of governance:
  once out-of-tree providers are external, we will leave their internal governance to their projects.
* **Cluster API:** provides a provider contract and migration guidance.
  Cluster API also lists some providers.
  We follow their lead by adhering to a conformance programme (ESO audit in the shape
  of tests), and removing any incompatible providers from our supported set list.

## Proposition

- Define objective maintenance status requirements.
- Give every provider an active, publicly identified and maintained, list of representatives.
- Add a capability to the project to notify representatives of provider-impacting core changes.
- Define gradual inactivity, deprecation, disablement, and removal processes.
- Prepare for independently distributed out-of-tree providers.

### Definitions

#### Definition: Provider Representative

!!! note
    The *Provider Representative* term is unique to this design document.
    The role is not new, it the member of a team `provider-<name>-reviewers`
    (officially named 'Reviewer, specialty track "Provider"') which is NOT a maintainer. 
    As "Reviewer, specialty track "Provider" but not a maintainer' is a bit
    long, I will use Provider Representative further.


THis section describes the expectations (_implicit contract_) we have and expect with our provider representatives.

A representative must be an identifiable individual who (cumulatively):

- follows the Code of Conduct and applicable CLA (because it is a member);
- understands the backend, SDK, or implementation;
- publicly discloses their affiliation;
- accepts this policy;
- is approved through ESO's governance process (this way it will be part of the teams).

Vendor employees are welcome but not required. Companies, organization accounts,
and bots do not satisfy the human representative requirement.

Representatives:

- review backend behavior, SDK use, authentication, and terminology;
- triage provider bugs and dependency updates;
- maintain provider related documentation, including capabilities and known limitations;
- respond to provider-impact notices;
- participate in our six-month health reviews (documented further).

They may record provider acknowledgement and receive scoped triage permissions.

This grants an **accelerated way to merge provider changes**!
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

Providers representatives may not:

- Update their group members autonomously (this is a maintainer duty).

Provider team (`provider-<name>-reviewers`) therefore contains:

- ad-interim and permanent maintainers (for ownership management)
- provider representatives

#### Updated Definition: "Maintained/Unmaintained" status for providers

While the code is not provided with any guarantees whatsoever, the term
**Maintained** provider encompasses the following:

1. the provider has its own team with at least one provider representative (2 is recommended);
2. any provider representatives' are _active_ at helping ESO succeeed
   (for example, SDK bumps are done);

If any of those requirements is not met, the provider will go to "Unmaintained".
"Maintained" status can be restored upon representative request to maintainers (which
will review if the criteria are met)

Lack of recent code changes does not impact the _maintained_ state of
a provider.

!!! note
    ESO-owned reference providers such as `fake`, `crd`, `kubernetes` also have dedicated teams.
    They are maintained _solely_ by (permanent and ad-interim) maintainers by default.
    For those ESO-owned reference providers, project maintainers may act as Provider Representatives
    and count toward the representative requirement.
    The "Maintained" criteria is always true for those.

#### New definition: Inactivity (Provider representative inactivity)

A representative becomes inactive after stepping down, losing role
requirements, or completing no qualifying activity for six months
and/or failing to answer a mandatory 30-day activity check
(provider audit/gate fixing).

Qualifying activity includes:

- reviews;
- triage;
- documentation improvements;
- codebase improvements:
  - dependency updates fixing (explained below);
  - testing improvements;
  - implement our expected interfaces or runtime helpers;
- be active upon pings/requests, for example at the periodic audit;

##### The detailed case of dependency updates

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

As explained earlier, if none of the provider representatives reply in the
30 day window, we will consider all the representatives as inactive.
This means we will start the process to move the provider as _unmaintained_.

##### The detailed case of ESO breaking changes or new interfaces

Any change to shared interfaces, helpers, authentication, metrics, errors, or
controller behavior will be labelled with impacted providers if possible, and
the review will be requested to the provider-<name>-reviewers.

The author will highlight migration instructions and, where practical,
a reference implementation.

If follow up work needs to be done, an issue/PR _may_ be created to highlight the change.
The author of the issue will add the `provider-<name>-reviewers` team to the issue/PR.

We expect our provider representatives to work on those issues and implement our
interface changes (See Deprecated status below) if they don't want to move to
a "Deprecated" status.

#### Updated definition: "Deprecated" status for providers

A provider is deprecated when it has not implemented ESO's latest interface changes within 6 months after notification.
It signals the future removal of the provider.

!!! NOTE
    A provider can be _unmaintained_ without being _deprecated_ (not enough people working on it);
    A provider can be _maintained_ and _deprecated_ (people are active but do not have the cycles to work on interface
    changes)

To start the deprecation process, a maintainer will edit PROVIDERMETADATA to add the provider's deprecation information
and add warning logs in the reconciler of such provider.
The PR will be reviewed by maintainers.

A release note will mention the deprecation for next release. 
The change of PROVIDERMETADATA will also cause the documentation of the provider to be updated
and deprecation status will be highly visible on the provider's landing page.

No design document is necessary for a provider deprecation event.

##### Post-deprecation: Disabling the provider

Any "Deprecated" provider may be disabed after 3 months of deprecation.

A disabled provider:

- makes no backend calls;
- creates, updates, or deletes no target data;
- reports a clear resource condition and event;
- rejects new uses where safely distinguishable; and
- logs deprecation.

Existing synchronized Secrets remain unchanged and may become stale.
ESO does not silently delete them. The technical disablement mechanism requires a
separate implementation design.

##### Post-disabling: Purging provider code

If no change happens to make the provider more maintained, the deprecated providers' code will be purged.
We will leave a minimum of 6 months after deprecation date before we purge the provider code.

The removal will be granted a major release.

#### Updated definition: "Stable" status for providers

A provider is "stable" when all the following criteria are met:

- It has implemented all our features;
- It is present in codebase for more than a year;
- It has at least two provider representatives;
- It is maintained;
- It is not deprecated;

!!! NOTE
    Stable is a way to demonstrate the high quality work on the provider.
    A provider who did not get the "Stable" badge does not mean the code is unstable,
    unmaintained or deprecated.

### Practical changes

#### Introduction of metadata file for all providers

We currently hold two places for representatives of a provider:

- The "Stablity and Support" page of our documentation holds a _single name_ near each provider
- The `provider-<name>-reviewers` team may contain more names.

In the future, a (machine-readable) registry (text file) will exist in our project
current active branch to record provider's metadata: PROVIDERMETADATA.
This will serve as _unique source of truth_ for provider metadata.

The text file records, per provider family:

- identifier (codename), full name;
- documentation location (page location in tree);
- whether the provider is in-tree or out-of-tree;
- code location (url to current's branch's in-tree folder location for current architecture,
  url of provider source for new generation architecture);
- provider representatives list;
- Maintenance status (Maintained, Unmaintained);
- Deprecation date (Filled when provider is recognized as _deprecated_);
- Introduction date (Filled after provider merge, when editing the PROVIDERMETADATA for the new provider);
- Minimum compatible ESO version ("v3.0" for our current architecture for example);
- Maximum compatible ESO version (unset, unless if provider is deprecated);
- Capabilities, unsupported features, flags, and feature gates (for in-tree providers only);
- Removal dates where applicable.

#### CODEOWNERS drift fix 

`.github/CODEOWNERS` should contain a line for every provider family.

Upon edition of the metadata file and on a monthly schedule, a "CODEOWNERS drift test"
(in CI) will run.

This compares the CODEOWNERS file with a generated output from the PROVIDERMETADATA.
If there is a difference, the test fails and highlights a problem with our CODEOWNERS.

#### `provider-<name>-reviewers` team first review

The maintainers ensure each of those teams are populated with at
least one active *Provider Representative*.

#### `provider-<name>-reviewers` team changes and future drift identification

Anyone can edit the metadata file to add themselves to the `provider-<name>-reviewers`.
The maintainers will ask the existing team if they are okay with the change.
If no one is objecting within time limits (see Inactivity), this is an OK.

Upon edition of the metadata file and on a monthly schedule, a "team membership test"
(in CI) will run.

The "team membership test" guarantees:

- All `provider-<name>-reviewers` team has at least 1 provider representative
  for a `Maintained` provider (fails otherwise) (for actual providers, this
  excludes maintainer only providers like `fake`);
- There is no drift between declared provider representatives in metadata file
  and github teams (the test therefore needs to check team memberships and
  know the maintainer list).

(This means that the CI will fail until we actually added the new member
into the team).

Next to this, the maintainers will perform a manual audit on a 6 months
basis, taking the pulse on the currently maintained providers (checking
our contacts are still valid).

### Changing our PR process 

Before every provider PR merge, provider changes will now require
approval by a Provider Representative, verifying that the
implementation is correct.

!!! note
    This means that unmaintained providers cannot have fixes until
    someone decide to step up as reviewer and take ownership of the provider.
    
    This is intentional.

When it is done, our eso-bot will add a label to the PR.

This provider approval becomes the prerequisite for maintainer's team
review. The maintainers team will approve that the change meets project
security, architecture, compatibility, and quality goals.

This partially solves the piling up of PRs.

### "Provider Stability and Support" page changes

While this page is at the top level, it is quite hidden inside from the
user's perspective.

A user who wants to configure a provider will look at the provider's page,
not at the "Provider Stability and Support".

Instead, we will therefore start each provider page with a standardized metadata
note, explaining the provider status.

This means introducing a documentation generator, editing each provider's
documentation, regenerating its metadata on such paged based on PROVIDERMETADATA.

The "Provider Stability and Support" gets updated:

- We remove the table "Provider Stability and Support Level" as it is now
  duplicate with providers' documentation;
- We update the table "Provider Feature Support" to ensure each provider is accurate:
  - The features are generated from PROVIDERSMETADATA
  - The first column containing the provider name will add a link to the provider's
    documentation page.

## The governance

### Code removal for unmaintained in-tree providers

The maintainers can decide to remove the code of an unmaintained provider at any
time, as the provider might become a security risk. The process is the following:

- Call for help to look for new provider representative;
- Wait for a month;
- If no new provider representative, announce removal for next major release;
- Remove unmaintained provider code, highlight as breaking change;
- Adapt PROVIDERMETADATA to include removal date;
- Release with increased major version.

This process can be stopped any time by a maintainer or new provider representative.

### The regular audit

A maintainer can start an audit at any time.
It is expected to have an audit on average every 6 months.

The audit is manual.

All audits are issues on the external-secrets/external-secrets repository with the name
"[YYYY-MM] Audit of providers"

#### Auditing the "Maintained" state: Test provider representative's responsiveness

In the issue, we will ask each provider representative to "Thumbs up" if they will
continue to maintain their providers.

No response within the time period means no (See inactivity).
Of course, other replies are also accepted, this is a manual process.

Any inactive provider representative is eventually removed.

Alternatively, if previous representatives show up again, start the
process to onboard them again.

#### Auditing the dependencies

The auditor will check if the provider has blocked/frozen/outdated deps.
If it's the case, the audit will mention it, and counts as a risk towards being
"Unmaintained" state (if an exception currently covers it) or counts as
"Unmaintained" (if no exception covers the current state).

#### Checking the "Deprecated" state: Is the code up to standards?

If the code is not up to standard (check the definition of "Deprecated" above), highlight
the differences in expectations in the audit.

Do not move it immediately as Deprecated, the provider might still be
in the 6 month grace period.

If outside the grace period, the auditor will follow the process outlined in this document,
section "Updated definition: "Deprecated" status for providers"

#### Auditing Provider capabilities (in-tree providers)

The auditor will compare the code declared capabilities (or from the API)
with what's declared in the PROVIDERMETADATA file.

Any drift is reported to the audit issue.

#### Auditing the "Stable" status

The audit is the opportunity to check if the provider can be upgraded to Stable, or
downgraded to remove their Stable status.

#### Auditing out-of-tree provider middleware capabilities (out-of-tree providers)

ESO only provides a conformance test suite.
As there can be many unknown out-of-tree providers, the ESO team will not audit
the providers code or conformance status. Even if the provider is in our table.

If a question arrives for an out-of-tree provider implementation, we will simply close the request
asking the user to reach the out-of-tree provider's point of contact (or their
kubernetes distribution support if applicable).

We will accept PRs that change PROVIDERMETADATA metadata about conformance/version
supportability, and request our provider representatives to intervene.

## Drawbacks

The health reviews and pings add administration for the ESO team.
Public status downgrades may impact user perception.

These costs are preferable to claiming support ESO cannot reasonably provide:
We consider transparency is better than security problems in this project, so
those drawbacks are acceptable.

## Acceptance Criteria

- We have added the PROVIDERMETADATA file
- We have added CI jobs
- We have added generators
- We have audited current `provider-<name>-reviewers`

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
