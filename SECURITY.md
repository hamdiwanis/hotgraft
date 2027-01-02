# Security policy

## Supported versions

Security fixes go into the latest release.

| Version | Supported |
|---|---|
| 0.9.x | :white_check_mark: |
| 0.8.x | :x: |
| 0.7.x | :x: |
| 0.6.x | :x: |
| 0.5.x | :x: |
| 0.4.x | :x: |
| 0.3.x | :x: |
| 0.2.x | :x: |
| 0.1.0 | :x: (retracted) |

## Scope

hotgraft is a development tool. Its agent loads code into the process it runs in, on request, so the main security boundary is **who can send it requests**. The agent listens only on a Unix socket in a folder private to the current user (mode 0700, socket 0600) and refuses folders owned by someone else, open to others, or replaced by a symlink.

Issues of interest include, for example:

- another local user being able to reach or impersonate an agent,
- `hgo` running code or reading files it shouldn't, given a project to build,
- anything that makes it unsafe to have `hgo` installed.

Programs built in hotgraft's dev mode are not meant for production. "The agent loads code" isn't a vulnerability in itself.

## Reporting a vulnerability

Please report privately through GitHub's [private vulnerability reporting](https://github.com/hamdiwanis/hotgraft/security/advisories/new), not a public issue. Include the version, platform and steps to reproduce.

You can expect an acknowledgement within a week. Once a fix is ready, it is released and the advisory is published, crediting you unless you prefer otherwise.
