## Commits and pull requests

Write commits, branches, pull requests, issues, code and docs in en-US.

Commit messages and pull request titles follow Conventional Commits, with one semantic change per commit, and credit only the human author. `.githooks/commit-msg` refuses anything else.

`mise install` turns on the hooks in `.githooks`. They also refuse a commit that fails `mise run lint`, and a push that fails the lint or `mise run test`. When a hook refuses, fix what it reports.

## Coding standards

Go code and its tests follow `CODING_STANDARDS.md`; read it before writing or reviewing either.

## Agent skills

### Issue tracker

Issues and specs live in GitHub Issues (`enzopita/nori`); roadmap, sprints and progress in the "Nori" GitHub Project. See `docs/agents/issue-tracker.md`.

### Triage labels

The five canonical roles, using their default names. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context. See `docs/agents/domain.md`.
