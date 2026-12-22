# Apps are Quadlets owned by systemd

The agent writes each app as a Quadlet file and lets the user's systemd run it, instead of creating containers through the Podman API. Apps then keep running when the server or the agent stops, and come back after a reboot without Nori's help.

Only the agent knows about Quadlet and Podman. The server speaks in terms of apps, so supporting another runtime later means changing the agent alone. We are not building a runtime abstraction until a second runtime exists.

Until then, the API shows two things in the words of Podman, because they are what a person looks for: the version of Podman on a machine, and the state of a container, such as `exited`. The server only passes them on, and decides nothing from them. A second runtime would change these two fields of the API as well.

## Considered Options

- **Podman REST API for the whole lifecycle**: simpler to call from Go and closer to how Docker-based platforms work. Rejected because Nori would become responsible for restarting apps, so an outage in Nori would become an outage in the apps.
