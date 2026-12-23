# The project is the isolation boundary

Everything on a machine runs as one Unix user, so by default a process that escapes its container lands on the user that controls every app. To prevent that, each project gets its own fixed range of user IDs and its own network, isolated from every other network. An escaped process then lands on an ID that owns nothing outside its project.

Network isolation is mandatory. The other protections are on by default:

- A process cannot gain more privileges than its container started with (`no-new-privileges`).
- A container has only the capabilities that Podman gives by default.

Only an `admin` of the whole installation can relax these two, because an escape puts every project of the machine at risk. They do it for one app at a time, and again for each new configuration of that app, so that nobody else can put another image under a protection that was relaxed for the first one. The audit log records it. Apps that nobody trusts belong on a separate machine.

## Considered Options

- **Automatic range per app (Podman's `UserNS=auto`)**: also separates apps of the same project. Rejected because the range can change whenever a container is recreated, which forces a change of ownership over the whole volume on every start and breaks volumes shared between apps.
- **One Unix user per project**: rejected because creating a project would need root (see ADR 0001).

## Consequences

- An attacker who escapes one app may reach the other apps of the same project.
- Each project keeps its own copy of the images it uses. Measured at about 300 MB for the Postgres image.
- The user needs a range of 16,777,216 IDs, enough for 256 projects (ADR 0013), configured while preparing the machine. Changing the range after apps exist breaks them.
- An app that drops the capabilities that Podman gives, and adds back some of them, has no more than any other. That relaxes nothing, so it needs only what any change of the app needs.
- An image that uses `sudo` inside the container needs `no-new-privileges` off.
- Networks need the `isolate` option. Separate Podman networks can still reach each other by IP without it.
- That option holds only if Podman writes the rules of the firewall with nftables. With iptables, the end of one isolated network opens the others until another one starts (netavark 1). People who also have Docker are told to choose iptables for the whole machine, so every app asks for nftables by itself. An app does not start where nftables does not work.
