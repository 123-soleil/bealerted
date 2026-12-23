# Security policy

## Supported versions

There is no release yet: fixes go to `main`. During 0.x, only the latest
release will receive security fixes.

## Reporting a vulnerability

**Do not open a public issue.** Report it privately through GitHub:
[Report a vulnerability](https://github.com/123-soleil/bealerted/security/advisories/new).

Please include:

- the output of `bealerted version` and the operating system;
- the relevant configuration, without secrets (passwords, tokens, webhook
  URLs);
- the steps to reproduce, and what an attacker gains.

AI tools are allowed to find vulnerabilities and write reports. Reproduce the
problem yourself before reporting it: unverified reports may be closed.

You should get a first answer within a week. Please keep the vulnerability
private until a fix is available. The advisory is then published with credit to
the reporter, unless they prefer otherwise.

## Scope

In scope, as the corresponding features are added:

- leaks of secrets in logs, API responses or notifications;
- authentication or authorization bypass;
- injection through alert labels, annotations or templates;
- requests to unintended destinations (SSRF);
- ways for an attacker to suppress alerts or exhaust resources.

Out of scope: vulnerabilities in the data sources or notification services
themselves, and attacks that require write access to the configuration.
