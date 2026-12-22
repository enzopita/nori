# Contributing

## Build and test

Install [mise](https://mise.jdx.dev), which brings the right versions of the other tools. Then:

```sh
mise install
mise run build   # static binaries for Linux, in dist/
mise run test
mise run test:race   # the same tests, on a nori that stops at a data race
mise run test:memory   # whether an idle server and agent stay within the memory budget
mise run test:machines   # on new virtual machines
mise run vulnerabilities   # known ones that Nori reaches, in Go and in the modules
mise run lint
```

`mise install` also turns on the Git hooks in `.githooks`. They refuse a commit that fails the lint, and a push that fails the lint or the tests. CI runs the same checks on every push, unless the same code already passed. It also looks for vulnerabilities every day, because a new one can appear in code that did not change. `dev` accepts only commits that passed `ci`, the check that stands for every job of `ci.yml`.

The build works from any system. The tests need Linux, so on Windows run them in WSL. They build the real `nori` command and run it the way a person would. They install no service on your computer, because a stand-in takes the place of systemd. Some need `curl`, or `unshare`, `nsenter` and `ip` to create a network of their own, and are skipped where those are missing or not allowed.

`test:memory` measures the binary that `mise run build` makes, and fails when an idle server or agent is above its limit. The limits are at the top of `test/memory_test.go`. The summary of a run of CI shows both values, except when the run skips the checks because the same code already passed.

`mise run test:machines` runs on any system with [Multipass](https://multipass.run), Windows included. It creates a virtual machine with Debian 13, one with Ubuntu 26.04 and one with Fedora 45, each with 1 vCPU and 1 GB, uses Nori on them with real services, restarts and Podman, and deletes them, even when a test fails. It never touches a virtual machine that it did not create.

## Before you write

- [Coding standards](CODING_STANDARDS.md): what reviews of Go code and its tests check
- [Glossary](GLOSSARY.md): what each term means
- [Decisions](docs/adr): why Nori works the way it does

Commit messages and pull request titles follow [Conventional Commits](https://www.conventionalcommits.org), with one semantic change per commit.
