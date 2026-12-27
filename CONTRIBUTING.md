# Contributing

Thanks for your interest in contributing to oxy!

## Workflow

1. **Open an issue** using the bug report or feature request form.
   Search existing issues first.
2. **Wait for a maintainer to approve it** with an explicit comment on the issue.
3. **Only then open a PR**, referencing the issue (`Fixes #123`).

PRs opened without an approved linked issue may be closed without review.
Trivial fixes (typos, documentation wording) don't need a prior issue.

Security vulnerabilities must be reported [privately](https://github.com/vulcand/oxy/security/advisories/new).

## Development

```shell
make test    # run the tests
make checks  # run golangci-lint
make         # clean, checks, and tests
```
