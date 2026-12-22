# Contributing to Kauri

Kauri is pre-alpha and changing quickly. For now, the most useful contributions
are issues and small pull requests. Please open an issue before starting
anything large.

Report security problems as described in [SECURITY.md](SECURITY.md), not in a
public issue.

## Sign off your commits

Kauri uses the [Developer Certificate of Origin](https://developercertificate.org)
(DCO). Signing off a commit certifies that you have the right to submit it under
the project's license. There is no contributor license agreement (CLA).

Add the sign-off with `-s`:

```sh
git commit -s
```

This adds a `Signed-off-by: Your Name <you@example.com>` line. CI checks that
every commit in a pull request has one, and that its email matches the commit's
author email. To fix commits you have already made:

```sh
git rebase --signoff origin/main
git push --force-with-lease
```

Merge commits are checked too, so update your branch by rebasing rather than
merging `main` into it.

## Making a change

- Write a test with your change. For a bug fix, add a test that fails without it.
- Run `gofmt -w .`, `go vet ./...` and `go test ./...` before you push. The
  [README](README.md#build-and-test) explains the tests that are off by default.
- Keep each pull request to one change.
- New dependencies must have a license compatible with AGPL-3.0-or-later. CI
  checks this.
- Start every Go file with this header:

```go
// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors
```

Contributions are licensed under [AGPL-3.0-or-later](LICENSE), like the rest of
the project.
