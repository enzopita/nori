# The gateway is Caddy, compiled into its own binary

The gateway uses Caddy as a Go library instead of a proxy of our own, because routing and automatic HTTPS are solved problems that are costly to maintain. It ships as `nori-gateway`, separate from the `nori` binary, because Caddy alone takes about 47 MB on disk and only machines with public apps need it. It runs directly on the machine and not in a container, which would hide the client's IP address.

## Considered Options

- **Our own proxy on top of CertMagic**: lighter, but we would maintain it. Rejected for the maintenance cost.
- **The official Caddy, installed separately**: no build on our side, but one more program for people to install and update.

## Consequences

- Every Caddy security fix requires a new gateway release, so the project must track Caddy releases automatically.
- Caddy answers 200 to unknown hosts by default. The gateway's configuration must always end with a rule that answers 404.
