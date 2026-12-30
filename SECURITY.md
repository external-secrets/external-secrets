# Security Policy

- [Security Policy](#security-policy)
  - [Reporting security problems](#reporting-security-problems)
    - [Before you report](#before-you-report)
    - [Report template](#report-template)
  - [Vulnerability Management Plans](#vulnerability-management-plans)
    - [Critical Updates And Security Notices](#critical-updates-and-security-notices)

<a name="reporting"></a>
## Reporting security problems

**DO NOT CREATE AN ISSUE** to report a security problem. Instead, please
[report it privately on GitHub](https://github.com/external-secrets/external-secrets/security/advisories/new)
or send an email to cncf-ExternalSecretsOp-maintainers@lists.cncf.io.
Both use the same [report template](#report-template).

### Before you report

Before submission, read our attack surface: the [threat model](https://external-secrets.io/latest/guides/threat-model/),
the [multi-tenancy guide](https://external-secrets.io/latest/guides/multi-tenancy/) and the
[security best practices](https://external-secrets.io/latest/guides/security-best-practices/). Cross-examine
your exploit against them: does it get past a rule that these guides say ESO enforces, or is it simply a
misconfiguration or ESO working as expected? A threat listed there is not a vulnerability by itself: the controls
listed with it are for the deployer to apply. What an administrator configured is trusted, including the endpoint a
store points to and whatever that endpoint answers.

Loop through your submission and compact it, until you get to the point where you begin to lose valid and useful data
for this submission. A report covers one issue: the set of mistakes in the code that the smallest reproduction
triggers. Show it once. If the same pattern applies elsewhere, name those places in Background.

Write the report yourself, in your own words. An AI tool may help you check it, with the rules in
[AGENTS.md](AGENTS.md), but must not draft it.

### Report template

Follow this template. Leave empty what only the fix can answer (the fixed version, what the fix does): the maintainers
complete it.

```markdown
## Impact

On affected versions with <preconditions>, a user who can <permission> can <effect>, despite <the setting or check the deployer relied on>.

<which deployments are not affected.>

## Manifests
<Manifest of each custom resource necessary to trigger the issue>
<ESO version you ran them on, and what you observed>

## Helm chart overrides
<Helm values you changed from the chart defaults, or "none">

## Incriminated code
<Analysis of which part of the code is the problem: filename, line span, and why the current code is problematic IN A SINGLE LINE>

## CWEs
<list of CWEs>

## Workarounds

Upgrade to v<X.Y.Z> (Helm chart <X.Y.Z>). If you cannot upgrade immediately:

- <action, with the exact flag, Helm value or fields to cover>

## Background

<How the feature works. What affected versions got wrong (without going technical). What the fix does. What behaves differently after the upgrade.>
<Also explain what looks like a workaround but is not, and why.>

## Proposed CVSS 3.1 Score
<CVSS3.1 score result>

## Proposed CVSS 4.0 Score
<CVSS4.0 score result>
```

- **Impact**: the effect first, then the preconditions, then what limits it. A deployer decides here whether to drop everything, so be exact about who is not affected.
- **Workarounds**: the upgrade first, then actions ordered from most to least effective. Say what each one leaves uncovered.
- **Background**: the place for the explanation. State changes that survive the upgrade (resources now skipped or rejected, data that is not cleaned up) in bold, because they cause the support questions.
- **CVSS 4.0 Score**: the resulting CVSS 4.0 vector string. No need for explanations.

Each written section should be a MAXIMUM of a couple of lines (except the manifests and the Helm chart overrides, which
can be longer). Reducing the text makes the intent crystal clear.

<a name="vulnerability-management"></a>
## Vulnerability Management Plans

### Critical Updates And Security Notices

We learn about critical software updates and security threats from these sources

1. GitHub Security Alerts
2. [Dependabot](https://dependabot.com/) Dependency Updates

## Helm Chart Security

Our Helm charts are designed for ease of use and general-purpose scenarios. We strongly recommend that you review the default configuration and harden it to fit your security requirements. 

You can do this by customizing the chart values, or by using our chart as a dependency and extending it with your own security measures, such as NetworkPolicies, Admission Control logic, or other controls.

Any misconfiguration caused by using the provided helm charts is not covered by our support policy - even if it leads to a security incident.

## Security Incident Response

Please follow the guide [SECURITY_RESPONSE.md](SECURITY_RESPONSE.md).
