# Contributing

Thanks for helping. Issues and pull requests are welcome.

## Before you start

- For a behaviour change, open an issue first. [docs/design.md](docs/design.md) explains the
  rules the proxy follows and why; changes to them need a design discussion.
- [AGENTS.md](AGENTS.md) has the practical details: code layout, which files must change
  together, and the behaviour that must not change by accident.

## Development

You need Go (see `go.mod`), [Task](https://taskfile.dev), Docker (for the Redis tests and
image builds), and for chart work Helm, kubeconform and yq.

```sh
task test        # unit tests
task ci          # everything CI runs: lint, govulncheck, all tests, chart checks
```

## Pull requests

- The PR title must follow [Conventional Commits](https://www.conventionalcommits.org/)
  (`feat: …`, `fix(cache): …`, `docs: …`). PRs are squash-merged and the title becomes the
  changelog entry.
- Add or update tests for behaviour changes.
- Keep the config example, chart values and README in sync when you change a setting.
- Don't bump versions or edit `CHANGELOG.md`: releases are automated.

By contributing you agree that your contribution is licensed under GPL-3.0-or-later.
