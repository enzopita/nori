# Real Podman and systemd

Everything that creates or changes an app is tested with the real Podman and the systemd of a user, in the tests of `test/podman_test.go` and of any other file of `test` whose names start with `TestPodman`. Permissions, the audit log and what else does not depend on Podman stay with the stand-ins, which are faster.

## Running them

| Where | Command |
| --- | --- |
| CI, on every push that changes code | The job `podman`, on Ubuntu 26.04 |
| This computer, as the current user | `mise run test:podman` |
| A new virtual machine | `mise run test:podman:machine` |

`mise run test` skips them. `test:podman` changes nothing before `nori doctor` finds the computer ready, and otherwise fails with what it says. A computer with only 65,536 subordinate IDs, which is what most systems give, is not ready: use the virtual machine, and do not change the computer of the person.

Choose tests with `-run`, as in `mise run test:podman:machine -run TestPodmanContainerGoesOn`. The machine is new each time.

## Writing a test

- **Start its name with `TestPodman`** and the test with `newPodmanMachine(t)`, which skips it in `mise run test`. It returns the computer that runs the tests, as it is: the home directory, the Podman and the systemd are those of the user.
- **Run only the agent there**, with `m.join(admin, name)`. The server and the people are computers of their own, as in the other tests, from `startServerAndSignIn(t)`.
- **The tests run at the same time, and the user can have containers.** Name what you create after `m.name`, and look only at that, as `containerNamed` does.
- **`m.clean` removes what has that name**, also after a failure, and fails the test if `m.leftovers` still finds something. When a test creates another kind of thing, such as a volume, a network or a secret, add it to both.
- **Use `m.createImage()`**, which makes a small image with `sh` and `sleep` and needs no registry. The registries limit how much CI can download.
- **`m.run` runs a program that the test needs to go on**, such as `m.run("systemctl", "--user", "restart", service)`. `m.journal` returns what a service printed. The journal receives it a moment later, so wait for it with `waitUntil`.
- **Restarting the machine is for `test/machines`**, as in `docs/agents/virtual-machines.md`.
