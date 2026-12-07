# Security policy

## Supported versions

Only the latest release receives fixes. Upgrade to it before reporting a problem.

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub:
**Security → Report a vulnerability** on
[this repository](https://github.com/johnbuluba/rreading-glasses-proxy/security/advisories/new).
Do not open a public issue.

Include what you found, how to reproduce it, and the version or commit you tested.
You should get a first answer within a week. Fixes are released as a new patch version and
credited in the advisory unless you prefer otherwise.

## Verifying artifacts

Release images and Helm charts are signed with cosign keyless signing; see
[Verifying releases](README.md#verifying-releases).

## Scope

In scope: this proxy, its container image and its Helm chart. Problems in
[rreading-glasses](https://github.com/blampe/rreading-glasses) itself or in a public
rreading-glasses instance belong to those projects.
