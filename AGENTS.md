## Commits and pull requests

Write commits, branches, pull requests, issues, code and docs in en-US. The exception is `README.pt-BR.md`: it states the same facts as `README.md`, in the same sections, as a Brazilian would write them. Change both in the same commit.

Commit messages and pull request titles follow Conventional Commits, with one semantic change per commit, and credit only the human author. `.githooks/commit-msg` refuses another format, and the credits to a tool that it knows how to find.

`mise install` turns on the hooks in `.githooks`. They also refuse a commit that fails `mise run lint`, and a push that fails the lint or `mise run test`. When a hook refuses, fix what it reports.

When the user asks for a merge, finish it by switching to `dev` and pulling.

## Coding standards

Go code and its tests follow `CODING_STANDARDS.md`; read it before writing or reviewing either.

## Behavior between machines

Validate every change to behavior between machines (joining, the connection between server and agent, removal, services) on two virtual machines before its pull request is ready, and put the output in its evidence. The tests are not enough: they run everything on one kernel. See `docs/agents/virtual-machines.md`.

## Apps

Everything that creates or changes an app has a test with the real Podman and systemd, which CI runs on every push. See `docs/agents/real-podman.md`.

## Agent skills

### Issue tracker

Issues and specs live in GitHub Issues (`enzopita/nori`); roadmap, sprints and progress in the "Nori" GitHub Project. See `docs/agents/issue-tracker.md`.

### Triage labels

The five canonical roles, using their default names. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context. See `docs/agents/domain.md`.
