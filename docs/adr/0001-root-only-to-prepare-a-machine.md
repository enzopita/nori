# Root is used only to prepare a machine

Running without root is what sets Nori apart from other self-hosted deployment platforms, so it is an absolute rule and not a default. Root is used once per machine, by the script that prepares it, which shows each change and asks before it makes any. It does only this:

- Install Podman and what it needs, or update one that is too old. On Arch Linux that updates the whole system, because Arch supports no other way to install a package.
- Make sure that something keeps the clock right, because packages and certificates look invalid with a wrong one.
- Create the unprivileged user, give it its range of user IDs, and enable lingering.
- Let users listen on ports from 80, and limit the CPU, memory and processes of what they run. These two settings apply to every user of the machine.

After that, no part of Nori uses root, sudo or a privileged helper of its own. Podman still relies on `newuidmap` and `newgidmap`, two small privileged programs that come with the operating system and are how rootless containers get their user IDs.

## Consequences

- Once a machine is prepared, Nori can never update the operating system, manage the firewall or install packages. Those stay with whoever administers the machine.
- A feature that needs root at runtime is rejected, even when competitors offer it.
