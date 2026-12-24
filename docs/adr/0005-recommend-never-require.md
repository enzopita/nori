# Recommend the safe path, never require it

Nori guides people to the setup with the smallest attack surface, but does not refuse other setups. The safe choice is always the default, each topic in the documentation has one recommended path, and choosing something less safe takes an explicit action that is recorded in the audit log. When a problem has a safe command that fixes it, `nori doctor` prints that command. Otherwise it gives the next safe step and directs you to the guide.

A private network between machines, such as Tailscale or WireGuard, is the main example. It is the recommended way to reach the server, but it is not a requirement, and Nori neither bundles nor manages it.

The one exception is running without root, which is a rule and not a recommendation (see ADR 0001).

## Considered Options

- **Enforce the safe setup**, for example by refusing to listen on a public address. Rejected because it ties every user to choices that depend on their own network and providers.
- **Bundle a VPN in the agent**. Rejected because embedding Tailscale measured about 32 MB per process before login, more than the agent's whole memory budget, and would tie Nori to one vendor.
