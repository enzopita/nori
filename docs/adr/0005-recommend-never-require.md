# Recommend the safe path, never require it

Nori guides people to the setup with the smallest attack surface, but does not refuse other setups. The safe choice is always the default, each topic in the documentation has one recommended path, and choosing something less safe takes an explicit action that is recorded in the audit log. `nori doctor` checks a machine and prints the exact command that fixes each problem, because Nori itself cannot use root.

A private network between machines, such as Tailscale or WireGuard, is the main example. It is the recommended way to reach the server, but it is not a requirement, and Nori neither bundles nor manages it.

The one exception is running without root, which is a rule and not a recommendation (see ADR 0001).

## Considered Options

- **Enforce the safe setup**, for example by refusing to listen on a public address. Rejected because it ties every user to choices that depend on their own network and providers.
- **Bundle a VPN in the agent**. Rejected because embedding Tailscale measured about 32 MB per process before login, more than the agent's whole memory budget, and would tie Nori to one vendor.
