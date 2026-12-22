# An app has a closed set of options

Nori knows every option that an app can have, and offers no field that passes arguments on to Podman. When people need an option that is missing, we add it with a name, a type and a check of its own.

Nori has to understand everything that it manages. An argument that it only passes on could undo the isolation of the project (ADR 0007) without anyone noticing, and Nori could not say whether the app still matches what was recorded, explain it on a screen or describe it in the API.

## Considered Options

- **A field for extra arguments of Podman**: covers every case from the first day, and other platforms offer it. Rejected for the reasons above, and because taking it away later would break the apps that use it.

## Consequences

- Some apps cannot run on Nori until it has the option that they need. Out of 1,259 public Compose files that we counted, about 15% use an option beyond the most common ones, and most of those options are in the first version.
