# Podman is the only runtime

Most people who could use Nori run their apps on Docker today, so a second runtime looks like the way to reach them. We rejected it, because Docker cannot keep two rules that Nori does not give up:

- With root, it breaks the rule that nothing runs as root (ADR 0001).
- Without root, it cannot give each project its own range of user IDs (ADR 0007). A container can only use the range of the whole daemon.

Without root, Docker also stops the containers when its daemon stops, and its option that avoids this does not work there. An update of Docker would then stop every app, which is what ADR 0003 avoids.

Nori is instead compatible with what these people already have: their images, including the short names that Docker completes with `docker.io`, and their Compose files (ADR 0011).

## Considered Options

- **Docker without root, with weaker isolation**: rejected because the same project would be safe on one machine and not on another, and people would have to know which.
- **Leave it for later**: rejected because time does not solve either problem, and a promise would keep people waiting for it.

## Consequences

- Nori cannot manage containers that stay on Docker. Both can run on the same machine, but Nori does not see the ones of Docker.
