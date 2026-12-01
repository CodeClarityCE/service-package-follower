<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/CodeClarityCE/identity/main/logo/vectorized/logo_name_white.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/CodeClarityCE/identity/main/logo/vectorized/logo_name_black.svg">
  <img alt="CodeClarity logo" src="https://raw.githubusercontent.com/CodeClarityCE/identity/main/logo/vectorized/logo_name_black.svg">
</picture>
<br>
<br>

Secure your software empower your team.

[![License](https://img.shields.io/github/license/codeclarityce/service-package-follower)](LICENSE)

<details open="open">
<summary>Table of Contents</summary>

- [CodeClarity Service - Package Follower](#codeclarity-service---package-follower)
  - [Contributing](#contributing)
  - [Reporting Issues](#reporting-issues)

</details>

---

# CodeClarity Service - Package Follower

The package follower imports the packages an SBOM lists into the knowledge database during an analysis. Once a day it also refreshes the published versions of every top-level dependency that a project's current analysis declares, so new versions reach the Updates list without re-analysing (ADR 0027). Only one replica runs the refresh at a time, and registry failures are only logged. Both imports hand the registry importer 50 names at a time, one batch at a time across the process, so the follower stays within its memory limit.

`PACKAGE_REFRESH_INTERVAL` sets how often the refresh runs, as a Go duration (default `24h`); `0` or `off` turns it off. Each replica refreshes a minute after it starts, then at every multiple of the interval in UTC (midnight UTC by default), so replicas tick together and one of them runs.

## Contributing

If you'd like to contribute code or documentation, please see [CONTRIBUTING.md](https://github.com/CodeClarityCE/codeclarity-dev/blob/main/CONTRIBUTING.md) for guidelines on how to do so.

## Reporting Issues

Please report any issues with the setup process or other problems encountered while using this repository by opening a new issue in this project's GitHub page.
