# Virtual machines

`mise run test:machines` validates behavior between machines: it creates one virtual machine of each supported system, each with 1 vCPU and 1 GB, runs the tests of `test/machines` on both at the same time, and deletes them. It takes about four minutes.

Run it where Multipass is installed. On Windows, that is Windows itself and not WSL, which has no route to the machines.

## Steps

1. **Add a test** in `test/machines` for every behavior that the change adds or alters between machines, and for the failures it handles: a server or an agent that stops, a machine that restarts, a network that drops. Done when each one has a test.
2. **Run it**. While you work on one test, choose it with `mise run test:machines -run TestName`. Done when the whole command passes, without `-run`.
3. **Check** that `multipass list` shows none of the machines that the run says it created. Only a run that was killed leaves them, and it printed the command that deletes them. Any other machine belongs to someone else.

## Writing a test

- **The tests share the two machines**, and find them as the test before left them. Start with `m.prepare(t)`, which makes a machine ready for Nori, and leave no container or service behind.
- **`onEach` runs a test on both machines at the same time.** For one that needs both together, such as a server and its agents, use `machines`.
- **`m.nori` runs `nori` as the user `nori`**, and `m.run` runs a shell command as a user who can use sudo. Each waits for the command to end, so start what must keep running with systemd.
- **`m.restart` starts a machine again.** Its address can change, so ask `m.address` for it again. The clock of a machine that has just started can be hours behind, for up to a minute.
- **Reach a machine only through these helpers**, which use SSH. `multipass exec` loses what a command writes to standard error, and sometimes never ends.
