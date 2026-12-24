# Apps are Quadlets owned by systemd

The agent writes each app as a Quadlet file and lets the user's systemd run it, instead of creating containers through the Podman API. Apps then keep running when the server or the agent stops, and come back after a reboot without Nori's help.

Only the agent writes Quadlet files and calls Podman to manage apps. The server speaks in terms of apps. There is no abstraction over runtimes, because Podman is the only one (ADR 0010).

The API still shows two things in the words of Podman, because they are what a person looks for: the version of Podman on a machine, and the state of a container, such as `exited`. It also shows that Podman cannot list the containers of a machine, which the agent reports. The server only passes these facts on, and decides nothing from them.

## Considered Options

- **Podman REST API for the whole lifecycle**: simpler to call from Go and closer to how Docker-based platforms work. Rejected because Nori would become responsible for restarting apps, so an outage in Nori would become an outage in the apps.
