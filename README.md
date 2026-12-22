# Kauri

Kauri is a free and open source file backup tool, written in Go. It embeds the
[Kopia](https://kopia.io) library to store encrypted, deduplicated backups.

Every backup Kauri makes is meant to stay restorable without Kauri, using only
the standard `kopia` tool and your recovery key.

## Status: pre-alpha

**Kauri is not ready for real data.** There is no release and nothing to
install yet. The only part being built today is the repository layer, which
creates and opens a backup repository in a local folder or in S3-compatible
storage, backs up to it and restores from it. S3 has only been tested with one
server, VersityGW.

Known limitation: a restored folder gets the modified time of the newest file
inside it, not its own. File times are restored exactly.

## Planned for the first beta

None of this works yet:

- a command-line tool
- a background service with a scheduler
- backups to SMB shares
- a desktop GUI
- installers

## Build and test

You need Go 1.26 or later. If yours is older than the toolchain named in
`go.mod`, Go downloads that toolchain by default.

```sh
go build ./...
go vet ./...
go test ./...
```

Some tests are skipped unless you turn them on with an environment variable:

| Variable | Effect |
| --- | --- |
| `KAURI_STOCK_KOPIA` | Absolute path to an [official Kopia v0.23.1](https://github.com/kopia/kopia/releases/tag/v0.23.1) binary. Runs the tests that restore a Kauri backup with it. |
| `KAURI_TEST_VERSITYGW` | Absolute path to a [VersityGW v1.12.0](https://github.com/versity/versitygw/releases/tag/v1.12.0) binary. Runs the S3 tests, which start it as a local S3 server. |
| `KAURI_TEST_VSS=1` | Runs the Volume Shadow Copy tests. Windows only, and needs an administrator prompt. |
| `KAURI_TEST_SMB_SHARE`, `KAURI_TEST_SMB_USER`, `KAURI_TEST_SMB_PASSWORD` | A share such as `\\localhost\kauri` that only this user can open, and their login. Runs the test that backs up to it from a Windows service. Windows only, and needs an administrator prompt. |

CI runs all of them.

### Module path

The Go module path is `github.com/j-stuff/kauri`, all lower case, even though
GitHub shows the repository as `J-Stuff/Kauri`. Go import paths are
case-sensitive, so use the lower-case form.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). To report a security problem, see
[SECURITY.md](SECURITY.md).

## License

Copyright The Kauri Authors

This program is free software: you can redistribute it and/or modify it under
the terms of the GNU Affero General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option) any
later version.

This program is distributed in the hope that it will be useful, but WITHOUT ANY
WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A
PARTICULAR PURPOSE. See the GNU Affero General Public License for more details.

The full text is in [LICENSE](LICENSE).

Kauri is not affiliated with or endorsed by the Kopia project.
