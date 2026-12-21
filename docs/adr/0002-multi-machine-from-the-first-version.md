# Multi-machine from the first version

Even small teams usually run more than one machine and want to manage them in one place. Nori is therefore split from the start into a central process, which serves the web UI and the API, and an agent on each machine, which manages that machine's containers.

## Considered Options

- **Single machine, with multi-machine added later**: much less work up front, because it needs no agent, no enrollment and no protocol between machines. Rejected because adding that boundary later would mean rewriting how every feature reaches the containers.
