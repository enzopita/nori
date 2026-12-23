# Virtual machines

`mise run test:machines` validates behavior between machines: it creates one virtual machine of each system that Nori is tested on, each with 1 vCPU and 1 GB, runs the tests of `test/machines` on all of them at the same time, and deletes them. It takes about 40 minutes.

Run it where Multipass is installed. It works from Windows and from WSL, which has no route to the machines: from there, the run uses the Multipass of Windows, and a small program of Windows, `test/machines/relay`, carries each connection. For the apps on one machine, `docs/agents/real-podman.md` has a faster one.

## Runs at the same time, on Windows

- **Each run uses a zone of Multipass that no other run uses**, because Windows cuts the network of a whole zone for a moment after a machine is created in it. The runs use `zone2` and `zone3`, so two of them fit at a time. A third one stops at once, and says which machines are in each zone.
- **No run uses `zone1`, unless `NORI_TEST_ZONES` names it**, as in `NORI_TEST_ZONES=zone1,zone2,zone3`. Multipass creates the machines of people there, such as `primary`, and each run would cut their network. Ask those people before you set the variable. Three runs also need more memory: they take 9 GB.
- **Each machine takes an address for 7 days**, even if it lives for a minute, and a zone has 253 of them. The run says how many are free, and stops before it creates anything if they are too few.
- For the same reason, a run prefers a zone without machines of people.
- **One machine at a time asks for its address**, among all the runs. A run waits until no other one creates machines, and creates the next of its own once the one before has an address. Each machine then keeps that as a fixed one, because all the machines of a zone would otherwise ask again together after each cut. This is a precaution, and makes a run up to 45 seconds longer. Both times that Windows stopped giving addresses, several machines had just asked at the same moment, but nobody proved that this was the cause.

## When no machine gets an address

On Windows, a run gives up on a machine that has no address after 2 minutes, and creates it again. If the second one has none either, the service of Windows that gives the addresses, `SharedAccess`, probably stopped working, as it did twice on 2026-12-23. Only starting it again helps.

**The run does that by itself if the task `Restart SharedAccess` exists.** Every machine loses its network for some seconds then, the ones of people too, so the run first waits until no other run uses its machines. It does it once at most, and then creates the machine for the last time.

If the run still ends with `no address from Windows`, create no machines and ask the person, who may have to restart Windows.

### Making the task

An administrator makes it once, in a PowerShell of the user who runs the tests, opened as an administrator. That user can then start the task, which does nothing but start the service again, and cannot change it:

```powershell
$program = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
$action = New-ScheduledTaskAction -Execute $program -Argument '-NoProfile -NonInteractive -Command "Restart-Service SharedAccess -Force; Start-Service SharedAccess"'
Register-ScheduledTask -TaskName 'Restart SharedAccess' -Action $action -User 'SYSTEM' -RunLevel Highest -Force
$user = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$tasks = New-Object -ComObject Schedule.Service
$tasks.Connect()
$tasks.GetFolder('\').GetTask('Restart SharedAccess').SetSecurityDescriptor("D:(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGX;;;$user)", 0)
```

To remove it, also as an administrator: `Unregister-ScheduledTask 'Restart SharedAccess'`.

### By hand

- With the task: `schtasks.exe /run /tn 'Restart SharedAccess'`, also from WSL. It returns before the service runs again, which takes about 4 seconds.
- Without it: ask the person to run `Restart-Service SharedAccess -Force` as an administrator. PowerShell can say that the service did not stop although it did.

Do it only when new machines get no address, never to be safe. Then judge only by whether a new machine gets one: `mise run test:podman:machine -run TestNoSuchTest` creates one and deletes it, in about a minute.

## Steps

1. **Add a test** in `test/machines` for every behavior that the change adds or alters between machines, and for the failures it handles: a server or an agent that stops, a machine that restarts, a network that drops. Done when each one has a test.
2. **Run it**. While you work on one test, choose it with `mise run test:machines -run TestName`. Done when the whole command passes, without `-run`.
3. **Check** that `multipass list` shows none of the machines that the run says it created. Only a run that was killed leaves them, and it printed the command that deletes them. Any other machine belongs to someone else.

## Writing a test

- **The tests share the machines**, and find them as the test before left them. Start with `m.prepare(t)`, which makes a machine ready for Nori, and leave no container or service behind. Go runs them in the order of the names of their files, and the first one in `prepare_test.go` needs new machines, so the name of a new file sorts after it.
- **`onEach` runs a test on every machine at the same time.** For one that needs two together, such as a server and its agents, use `pair`, which has Debian and Ubuntu, and do with `step` what each of the two can do at the same time as the other.
- **`install` installs a server as a service, and `join` adds a machine to it.** When the test ends, the machines have no service, app, container or data of Nori. The images of the apps in `service_app_test.go` are the ones of Docker Hub, which Podman downloads from `mirror.gcr.io`, because Docker Hub allows only 100 downloads per hour. Before you use a new image, check that the mirror has it. The private images come from `startPrivateRegistry`, a registry in a container on one of the machines. Two users take part: `nori` runs Nori, and the person who gives commands to it is another one, so that nobody needs to be logged in as `nori`.
- **`m.private` is the address of a machine in a network between all of them.** It never changes, and like the one of a VPN, it appears some seconds after the machine starts, when the services run already. To cut the network without a trace, use `ip route add blackhole`.
- **`m.nori` runs `nori` as the user `nori`**, and `m.run` runs a shell command as a user who can use sudo. Each waits for the command to end, so start what must keep running with systemd. `userSystemctl` starts a command for the services of `nori`.
- **`m.restart` starts a machine again.** The address that `m.address` gives can change, so use `m.private` for what must find the machine later. The clock of a machine that has just started can be hours behind, for up to a minute. `m.losePower` does it without stopping anything first. If commands of Podman write at that moment, use `m.losePowerExceptOnFedora`, because btrfs can then damage the database of Podman.
- **`m.hold` makes systemd wait right before it stops or starts an app**, so that a test can interrupt Nori there. It ends when the test says so, or when the machine starts again. `m.record` is what the agent wrote down of an operation, for while the server is away.
- **Reach a machine only through these helpers**, which use SSH. `multipass exec` loses what a command writes to standard error, and sometimes never ends.
