<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/banner/nori-banner-dark.svg">
    <img src="brand/banner/nori-banner-light.svg" width="100%" alt="Nori. Stability in motion.">
  </picture>
</p>

<p align="center"><strong>English</strong> · <a href="README.pt-BR.md">Português (Brasil)</a></p>

Nori is being built as one place to run and look after your apps across one or more Linux machines. When apps are spread around, you end up connecting to each machine just to find what is running. Existing platforms can demand root access everywhere, use a large share of a small machine's memory, and leave little record of who changed what.

Nori creates apps from images, opens their ports on the machine itself, and changes, starts, stops, and removes them, but does not give them storage or keep their secrets yet, and there is no web interface. Today it gives you a command line view of your machines, their apps and containers, access, and activity.

## What works today

Create an app from an image with one command, on the machine that you choose. Nori downloads the image, starts the app, and tells you whether it keeps running. You see the state of your apps on every machine. They come back on their own when they fail or when a machine restarts, even if Nori is stopped. One that you stopped stays stopped until you start it. Their data stays in volumes, and a database gets one even if you did not mention it. Apps of the same project reach each other by name, and those of another project cannot reach them.

Change an app without fear. Nori downloads the new image before it stops anything, and if the new version does not become ready, it goes back to the previous one by itself. An app can have a health check that says whether it really works, or be a job, such as the migration of a database, which runs once and never again by itself. When two people change the same app, neither overwrites the other. Each change is kept as a revision, with who made it and what is different, and one command takes the app back to an older one. If someone changes an app by hand on its machine, Nori shows what is different, and undoes it only when you ask. You also read what your apps write without connecting to their machines. When you do not need a project anymore, one command removes it from every machine, and asks about its data separately.

Bring a project that you already have in a Docker Compose file. Nori shows what it would create before anything exists: the apps, what is different from Docker, and everything that has to change first. If you agree, it creates exactly that on one machine, and starts each app after the ones that it needs. It downloads every image first, so an image that fails leaves nothing behind. The data that you have in Docker stays there.

See every machine, whether it is online, and when an offline machine was last seen. Nori shows the containers that run under its own user on all of them, including stopped ones. The ones that root or other users run do not show up. You can give each person or tool its own access with only the permissions it needs, then revoke that access at any time. The audit log shows who did what and when, including actions Nori refused. It cannot be edited or deleted through Nori.

## Why Nori feels different

Adding a machine takes one command. The machine opens no port, and it reconnects on its own after the network fails. When something is not ready, Nori explains what is wrong, why it matters, and which command fixes it.

Preparing a machine uses root once. The setup script shows every change and asks before applying it. Afterward Nori runs as an ordinary user, so a flaw in it does not hand over the whole machine. The containers that it did not create stay as they are, and those and your apps keep running if Nori stops or gets updated.

Nori is designed to leave the memory for your apps, and its tests fail when it uses more than planned. You decide where each app runs. Nori does not form a cluster or move apps between machines on its own.

## What's next

The next work is storage and secrets for apps, first from the command line and then through a web interface. After that come publishing apps on your own domain with automatic HTTPS and updates that keep them online, deploying straight from a Git repository, backups, and letting AI assistants work with Nori within the access you grant.

## Learn more

- [Guide](docs/guide.md) to set Nori up, use it, and keep it running.
- [Contributing](CONTRIBUTING.md) to build and test.
- [Glossary](GLOSSARY.md)
- [Architecture decisions](docs/adr) explaining why Nori works the way it does.
- [Brand](brand)
- [License](LICENSE): AGPL-3.0.
