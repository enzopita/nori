# Real Podman and systemd

Everything that creates or changes an app is tested with the real Podman and the systemd of a user, in the tests of `test/podman_test.go` and of any other file of `test` whose names start with `TestPodman`. Permissions, the audit log and what else does not depend on Podman stay with the stand-ins, which are faster.

## Running them

| Where | Command |
| --- | --- |
| CI, on every push that changes code | The job `podman`, in parts that run at the same time, on Ubuntu 26.04 |
| This computer, as the current user | `mise run test:podman` |
| A new virtual machine, with Ubuntu 26.04 | `mise run test:podman:machine` |
| One with Debian 13 or Fedora 45 | `mise run test:podman:machine debian`, or `fedora` |

`mise run test` skips them. `test:podman` changes nothing before `nori doctor` finds the computer ready, and otherwise fails with what it says. A computer with only 65,536 subordinate IDs, which is what most systems give, is not ready: use the virtual machine, and do not change the computer of the person.

Choose tests with `-run`, as in `mise run test:podman:machine -run TestPodmanContainerGoesOn`. The name of a system comes before it. The machine is new each time.

CI changes in Ubuntu only what `nori doctor` asks for, and Ubuntu lets no ordinary user create namespaces. A test that calls `needNamespaces` runs in a step of its own, after the ones of the first part, which allows it: add its name to `NEEDS_NAMESPACES` in the job `podman`.

## Writing a test

- **Start its name with `TestPodman`** and the test with `newPodmanMachine(t)`, which skips it in `mise run test`. It returns the computer that runs the tests, as it is: the home directory, the Podman and the systemd are those of the user.
- **Run only the agent there**, with `m.join(admin)`, or with `m.joinWithProjects(names...)` for a test that creates apps. It gives the projects ranges of user IDs that no other test has, because Nori refuses two projects with the same range on one machine. The server and the people are computers of their own, as in the other tests, from `startServerAndSignIn(t)`.
- **The tests run at the same time, and the user can have containers.** Name what you create after `m.name`, and look only at that, as `containerNamed` does.
- **`m.clean` removes what has that name**, also after a failure, and fails the test if `m.leftovers` still finds something. It knows what Nori creates for `m.projects`. When a test creates another kind of thing, such as a configuration file, add it to both.
- **The images of apps come from `m.startRegistry()`**, a registry in the test that answers for Docker Hub. Its `push` adds an image whose only program is the one of the tests, which `runAsApp` starts: `serve` answers over HTTP, `count` answers with how many times it started, which it keeps in a folder, `end` ends after a while, `need` ends once another app does not answer, `signal` ends some time after a signal, with an exit code that says which one, `write` writes to its log, and `fail` says why and ends. `read` prints a file, such as `/proc/1/environ` with the variables of the app. With `podman exec`, `fetch` asks another app, `file` prints a file with its owner and mode, and `overwrite` and `open` try to change the content of a file and its permissions. `check`, or no argument, is a health check, which fails after `break` until `mend`, or always with the variable `BROKEN`. `same` is one too, which fails unless its argument is the value of the variable `EXPECTED`. Podman finds the health check of an image only with `ofDocker`. `hold` makes a download wait. No test downloads from the internet, because the registries limit how much CI can.
- **A private image comes from `m.startPrivateRegistry(login{...})`**, which asks for the password, or for a token that it gives for the password. Its images have the address of the registry in their names. One machine can use it beside the public one, and an image that is `copied` has the same ID as the one without that, and another digest, as when a person copies an image to a registry of their own. With `repeats`, it answers any request that has a credential with a status and that credential, as Podman then says. Use a password from `rand.Text()`, and check with `m.checkKeepsNothing(password)` that no file, process or journal of the machine has it, not even only its start.
- **Every secret of a test is looked for** in what Nori prints and in its data, without asking for it. On the machine, call `m.checkShowsNoSecret(created)`, which looks in the unit, in what Podman and systemd say of the app, in the events of Podman, in the journal, and in the arguments of the programs that run. An app that has one in its entrypoint, its command or its health check has it in its unit: say so with `exposesSecrets`.
- **A test that damages what Podman keeps uses `m.ownStore()`**, which gives Podman other folders through `XDG_DATA_HOME`, `XDG_CONFIG_HOME` and `XDG_RUNTIME_DIR`, and stops the test if Podman uses anything else. `CONTAINERS_STORAGE_CONF` is not enough: for an ordinary user, Podman 5.4 ignores the `graphroot` and the `runroot` of that file and goes on using the store of the user, while newer versions do not. Never give Podman another `tmp_dir` for the store of the user: it then believes that the machine restarted, and resets the state of every container there. In a user namespace that the test creates, use a stand-in, because Podman cannot work there and deletes the `pause.pid` of the user.
- **For a container that Nori does not manage, use `m.createImage()`**, which makes a small image with `sh` and `sleep`.
- **They drive the nori that is released**, which waits 10 seconds for an app to be ready, so each app costs that, and 2 minutes for one that does not become ready. Create several at once with `--no-wait`. The other tests build a nori that waits less. For the 10 minutes after which failures are forgotten, `shortStableTime` is a second nori, which waits 20 seconds.
- **To make an app fail for as long as a test needs**, use `createNeedy`, whose `blog/web` fails while `blog/db` is stopped. `waits` has how long systemd waited before each attempt. `systemctl --user start` makes the next attempt at once and counts like the others, so a test gets in seconds to where an app is after minutes.
- **`m.run` runs a program that the test needs to go on**, such as `m.run("systemctl", "--user", "restart", service)`. `m.journal` returns what a service printed. The journal receives it a moment later, so wait for it with `waitUntil`.
- **Restarting the machine is for `test/machines`**, as in `docs/agents/virtual-machines.md`.
