# Root is used only to prepare a machine

Running without root is what sets Nori apart from other self-hosted deployment platforms, so it is an absolute rule and not a default. Root is used once per machine, to install Podman, create the unprivileged user, enable lingering and allow ports 80 and 443. After that, no part of Nori uses root, sudo or a privileged helper of its own. Podman still relies on `newuidmap` and `newgidmap`, two small privileged programs that come with the operating system and are how rootless containers get their user IDs.

## Consequences

- Nori can never update the operating system, manage the firewall or install packages. Those stay with whoever administers the machine.
- A feature that needs root at runtime is rejected, even when competitors offer it.
