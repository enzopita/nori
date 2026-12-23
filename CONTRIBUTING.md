# Contributing

## Build and test

Install [mise](https://mise.jdx.dev), which brings the right versions of the other tools. Then:

```sh
mise install
mise run build   # static binaries for Linux, in dist/
mise run test
mise run test:race   # the same tests, on a nori that stops at a data race
mise run test:memory   # whether the server and the agent stay within the memory budget
mise run test:podman   # with the real Podman and systemd of your user
mise run test:podman:machine   # the same, on a new virtual machine
mise run test:machines   # on new virtual machines of each system
mise run vulnerabilities   # known ones that Nori reaches, in Go and in the modules
mise run lint
```

`mise install` also turns on the Git hooks in `.githooks`. They refuse a commit that fails the lint, and a push that fails the lint or the tests. CI runs the same checks on every push, unless the same code already passed. It runs the tests in parts, at the same time, and a new test is in one of them without any change: `mise run test:race:part 1 4` runs the first of four, and `mise run test:podman:part 1 3` the first of three with the real Podman. It also looks for vulnerabilities every day, because a new one can appear in code that did not change. `dev` accepts only commits that passed `ci`, the check that stands for every job of `ci.yml`.

The build works from any system. The tests need Linux, so on Windows run them in WSL. They build the real `nori` command and run it the way a person would. They install no service on your computer, because a stand-in takes the place of systemd. Some need `curl`, or `unshare`, `nsenter` and `ip` to create a network of their own, and are skipped where those are missing or not allowed.

`test:memory` measures the binary that `mise run build` makes, and fails when the server or the agent is above its limit: idle, after the largest document that an app can have, after the largest import, or while callers follow logs without reading them. Idle is 10 seconds after the last work. The limits are at the top of `test/memory_test.go`. It measures three servers and their agents in each case, because the same work leaves more memory in one process than in another. The summary of a run of CI shows the highest and the lowest value, except when the run skips the checks because the same code already passed.

`mise run test:podman` runs the tests that use the real Podman and systemd. CI runs them on Ubuntu 26.04 on every push that changes code, and a pull request cannot be merged without them. On your computer, they run as you and need what a machine of Nori needs. If something is missing, the command fails and shows what `nori doctor` says. Each test removes what it created, unless something kills it: then remove what has a name that starts with `nori-test-`. To leave your computer as it is, use `mise run test:podman:machine`, which needs [Multipass](https://multipass.run). It creates a virtual machine with Ubuntu 26.04, prepares it, runs the same tests there and deletes it. In WSL, it uses the Multipass of Windows. How to write these tests is in [Real Podman and systemd](docs/agents/real-podman.md).

`mise run test:machines` runs on any system with Multipass, Windows included. It creates a virtual machine with Debian 13, one with Ubuntu 26.04 and one with Fedora 45, each with 1 vCPU and 1 GB, uses Nori on them with real services, restarts and Podman, and deletes them, even when a test fails. It never touches a virtual machine that it did not create.

## Before you write

- [Coding standards](CODING_STANDARDS.md): what reviews of Go code and its tests check
- [Glossary](GLOSSARY.md): what each term means
- [Decisions](docs/adr): why Nori works the way it does

Commit messages and pull request titles follow [Conventional Commits](https://www.conventionalcommits.org), with one semantic change per commit.
