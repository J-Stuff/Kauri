# Guidance for coding agents

Kauri is a file backup tool in Go that embeds the Kopia library. It is
in beta. See [README.md](README.md) for status and
[CONTRIBUTING.md](CONTRIBUTING.md) for how to submit changes.

## Layout

- `cmd/kauri`: the command-line program and the background service.
- `internal/agent`: jobs, schedules and stored keys. What the service does.
- `internal/api`: how the command line and the service talk. Administrators only.
- `internal/privatedir`: folders that only administrators can open.
- `internal/repo`: the repository layer. The only package that imports Kopia.
- `internal/recoverykey`: the recovery key format.
- `internal/smb`: logging in to Windows file shares. Windows only.
- `internal/volume`: finding a disk again after its drive letter or mount point
  changed, and snapshots: of Linux file systems, and shadow copies on Windows.
- `packaging`: builds and tests the installers. `test-install.sh` changes the
  computer it runs on: use it only in CI or a throwaway machine.

Everything except `main` packages lives in `internal/`. The module path is
`github.com/j-stuff/kauri`, in lower case. `go.mod` pins Kopia to v0.23.1 through
a `replace` to a fork with no source patches.

## Commands

```sh
gofmt -l .        # must print nothing
go vet ./...
go build ./...
go test -race ./...
go test -run TestName ./internal/repo
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
```

Set `KAURI_STOCK_KOPIA` to the absolute path of an official Kopia v0.23.1 binary
to run the tests that restore with it, and `KAURI_TEST_VERSITYGW` to that of
VersityGW v1.12.0 to run the S3 tests. Set `KAURI_TEST_VSS=1` in an administrator
prompt on Windows to run the `TestVSS` tests and `TestInstalledWindowsService`.
`TestFullDisk` needs a small disk, `TestRealSnapshots` root and disks that have
snapshots, and the `internal/smb` test a file share; see
[README.md](README.md#build-and-test). Without these the tests skip, and a
skipped test proves nothing: say so when you report results.

## Firm rules

1. Every backup must be restorable with the stock `kopia` tool and the recovery
   key alone. Don't add anything to the storage format that breaks this.
2. Never write to or delete from a target that hasn't been positively identified
   as the expected repository. If in doubt, stop and return an error.
3. Data is encrypted before it leaves the machine. The recovery key step can't be
   skipped. Never log a recovery key.
4. Only `internal/repo` imports Kopia. Other packages use its API.
5. Dependencies must have an AGPL-compatible license. CI enforces an allowlist.
   Don't widen it to make a check pass.
6. Write the test first and watch it fail. Don't weaken or skip a test to get a
   change through.
7. No CGO outside a future GUI.
8. This public repository is self-contained. Don't refer to private documents,
   and don't commit secrets or personal details.

Start every Go file with:

```go
// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors
```

Sign off commits with `git commit -s` only when the person you work for has
agreed to it: the sign-off is their legal statement, not yours.
