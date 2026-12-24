# Compose files are converted once

People who come from Docker describe their apps in Compose files. Nori reads such a file once and creates a project from it, with one app for each service. From then on, what Nori recorded is what counts, and changing the file changes nothing.

Before it creates anything, Nori lists what it cannot convert. It never leaves something out in silence, because an app that runs without a part of its configuration is harder to understand than one that was not created.

## Considered Options

- **Keep the file as the source of truth**, and apply it again when it changes. Rejected because a change made in Nori would then have to go into a file that Nori does not own, or be lost the next time.
- **Run the file with `podman compose`**: it covers more of the format. Rejected because it needs another program on each machine, and its containers do not belong to systemd (ADR 0003).
