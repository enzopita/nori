# A project has the same user IDs on every machine

Each project has its own range of user IDs (ADR 0007), and the same range of group IDs. The server chooses the range when it creates the project, and the project uses it on every machine where it has something. The range counts inside the IDs that the system gives to the user `nori`, which can start at another number on each machine. The files of a volume then keep their owners when the volume goes to another machine, which moving an app and restoring a backup both need.

We checked it between Debian 13 and Ubuntu 26.04, on machines whose user `nori` had a different ID and a different range from the system. An app could read and write a volume that came from the other machine. With another range for the project, the files belonged to nobody.

## Considered Options

- **A range chosen by each machine**: allows 256 projects on each machine instead of 256 in total. Rejected because every volume that moves would need new owners for all of its files.

## Consequences

- An installation has at most 256 projects.
- The range of a project that was removed can go to a new one. A machine that still has something of the old project, such as one that was forgotten and came back, must refuse the new one until that is gone.
