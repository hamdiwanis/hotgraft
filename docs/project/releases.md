# Releases and support

## What is supported

| | |
|---|---|
| Go | 1.25, 1.26 and 1.27 |
| Platforms | Linux, macOS and Windows, amd64 and arm64 ([details](../getting-started.md#requirements)) |

CI tests each of these versions on each platform. With another version of Go, building your program stops with [`hotgraft_supports_go1_X_to_go1_Y_only`](../guide/troubleshooting.md#hotgraft-supports-go1-x-to-go1-y-only): a new Go release needs a new release of hotgraft.

hgo itself can be built with any of these versions: the one that is right for your program is the Go command it runs, `go` in your `PATH` or [`-go`](../guide/cli.md). Only to patch [changed struct fields](../guide/what-patches-live.md#struct-fields), hgo has to read what the compiler wrote about types, and for that it must not be built with an older version than the program. It restarts the program otherwise, and says so: install hgo again after a Go update (1.26 to 1.27).

There is no fixed period for which a version of Go, a platform or a release of hotgraft is supported. Fixes, also for [security problems](security.md), go into the latest release; older ones don't get them.

## Version numbers

Versions follow [Semantic Versioning](https://semver.org/). Before 1.0 that promises little: a new minor version (0.5 to 0.6) may change commands, flags, output and package `reload`. The [changelog](changelog.md) says what changed. For scripts there is [`hgo run -json`](../guide/cli.md#json), whose events have a version number of their own.

hgo carries the agent it adds to your program, so the two always match.

## Which version is running

```sh
hgo version
go version -m "$(command -v hgo)"     # also the version of Go and the commit it was built from
```

`hgo version` prints the released version, such as `hgo v0.5.0`. If you built it from a checkout, it is a version made from the commit, such as `v0.5.1-0.20261225043013-d0b371b7a9a0`, with `+dirty` if there were uncommitted changes, or `devel` if the go command could not ask git.

## Check a download

`go install` does this itself: the go command compares the source with Go's [checksum database](https://go.dev/ref/mod#checksum-database).

[Binaries](../getting-started.md#binaries), which releases have from v0.6.0 on, come with `SHA256SUMS`. Download it to the same folder:

```sh
sha256sum --check --ignore-missing SHA256SUMS         # Linux
shasum -a 256 --check --ignore-missing SHA256SUMS     # macOS
```

On Windows, compare the output of `Get-FileHash hgo_windows_amd64.zip` with the line in the file.

That finds a broken download. To know that GitHub built the file from this repository, check its [attestation](https://docs.github.com/en/actions/concepts/security/artifact-attestations) with the [GitHub CLI](https://cli.github.com), here for v0.6.0:

```sh
gh attestation verify hgo_linux_amd64.tar.gz --repo hamdiwanis/hotgraft \
  --signer-workflow hamdiwanis/hotgraft/.github/workflows/release.yml --source-ref refs/tags/v0.6.0
```

You can also build the files yourself. The same commit and version of Go give the same `SHA256SUMS` on any machine:

```sh
git clone --branch v0.6.0 https://github.com/hamdiwanis/hotgraft && cd hotgraft
GOTOOLCHAIN=go1.27.5 go run ./internal/release -version v0.6.0     # the version go version -m prints
```

`hgo.spdx.json` lists what is in hgo (an SBOM, in SPDX format): the version of Go, whose standard library is part of it, and the code copied from other projects. hotgraft has no other dependencies.
