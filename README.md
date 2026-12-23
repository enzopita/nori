<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/banner/nori-banner-dark.svg">
    <img src="brand/banner/nori-banner-light.svg" width="100%" alt="Nori. Stability in motion.">
  </picture>
</p>

<p align="center"><strong>English</strong> · <a href="README.pt-BR.md">Português (Brasil)</a></p>

Nori is being built as one place to run and look after your apps across one or more Linux machines. When apps are spread around, you end up connecting to each machine just to find what is running. Existing platforms can demand root access everywhere, use a large share of a small machine's memory, and leave little record of who changed what.

Today, you use Nori from the command line. It creates apps from images, keeps their data and their passwords, and changes, starts, stops, and removes them on any of your machines. There is no web interface yet, and Nori does not put apps on the internet yet either: each one answers only on its own machine, and Nori gives you the command that opens it on your computer.

## What works today

Create an app from an image with one command, on the machine that you choose. Nori downloads the image, starts the app, and tells you whether it keeps running. You see the state of your apps on every machine. They come back on their own when they fail or when a machine restarts, even if Nori is stopped. One that you stopped stays stopped until you start it. Their data stays in volumes, and a database gets one even if you did not mention it. Apps of the same project on the same machine reach each other by name, and those of another project cannot reach them.

Change an app without fear. Nori downloads the new image before it stops anything, and if the new version does not become ready, it goes back to the previous one by itself. An app can have a health check that says whether it really works, or be a job, such as the migration of a database, which runs once and never again by itself. When two people change the same app, neither overwrites the other. Each change is kept as a revision, with who made it and what is different, and one command takes the app back to an older one. If someone changes an app by hand on its machine, Nori shows what is different, and undoes it only when you ask. You also read what your apps write without connecting to their machines. When you do not need a project anymore, one command removes it from every machine, and asks about its data separately.

Keep passwords and keys as secrets. The server encrypts them, only the apps of their project can use them, and no command shows them again. When a password changes, one command gives the new one to every app that uses it. A project can have the password of a private registry too, so its apps can run images that are not public.

Bring a project that you already have in a Docker Compose file. Nori shows what it would create before anything exists: the apps, what is different from Docker, and everything that has to change first. If you agree, it creates exactly that on one machine, and starts each app after the ones that it needs. It downloads every image first, so an image that fails leaves nothing behind. The data that you have in Docker stays there.

See every machine, whether it is online, and when an offline machine was last seen. Nori shows the containers that run under its own user on all of them, including stopped ones. The ones that root or other users run do not show up. If a machine never comes back, Nori can forget it, and your projects go on without it. You can give each person or tool its own access with only the permissions it needs, then revoke that access at any time. The audit log shows who did what and when, including actions Nori refused. It cannot be edited or deleted through Nori.

AI agents can work with Nori too. It prints instructions that always match your version, and they tell the AI agent to look before it changes something and to ask you before it deletes anything. The access that you give it decides what it can really do.

## Why Nori feels different

Adding a machine takes one command. The machine opens no port, and it reconnects on its own after the network fails. When something is not ready, Nori explains what is wrong, why it matters, and which command fixes it.

Preparing a machine uses root once. The setup script shows every change and asks before applying it. Afterward Nori runs as an ordinary user, so a flaw in it does not hand over the whole machine. The containers that it does not manage stay as they are, as long as none of them has a name that Nori reserves for its apps, `nori-app-<id>`. Those and your apps keep running if Nori stops or gets updated.

Nori is designed to leave the memory for your apps, and its tests fail when it uses more than planned. You decide where each app runs. Nori does not form a cluster or move apps between machines on its own.

## Roadmap

A checked box is something that Nori does today, with a test that proves it. The phases come in this order. The ones that did not start yet are only a direction, and they can change.

### Phase 0: Skeleton (done)

- [x] Prepare a machine once with root, and run without root from then on
- [x] Check whether a machine is ready, and see which command fixes what is not
- [x] Add a machine with one command, without opening a port on it
- [x] See every machine, and the containers of all of them, in one place
- [x] Give each person or tool its own access, and take it back at any time
- [x] See who did what and when, including what was refused

### Phase 1: Manage apps (in progress)

- [x] Create an app from an image, and start, stop, restart, and remove it
- [x] Bring apps back after a failure or a restart of the machine
- [x] Give an app its settings, config files, and limits of memory and processor
- [x] Keep the data of apps in volumes
- [x] Keep passwords and keys encrypted, as secrets that apps use by name
- [x] Replace a secret in all the apps that use it, at once
- [x] Use images from a private registry
- [x] Check the health of an app, and go back by itself when a change does not work
- [x] See each change that an app had, and go back to an older one
- [x] Start an app only after the ones that it needs, such as its database
- [x] Run a job once, such as the migration of a database
- [x] Read and follow what an app writes
- [x] Open an app on your computer, through SSH
- [x] Keep the apps of one project out of reach of the others
- [x] Give someone access to some projects only
- [x] See what someone changed by hand on a machine, and undo it when you ask
- [x] Remove a project from every machine, with everything in it
- [x] Forget a machine that is gone for good
- [x] See what a Docker Compose file would create
- [x] Create a project from a Docker Compose file
- [x] Teach an AI agent to use Nori
- [ ] Do all of this in a web interface

### Phase 2: Publish

- [ ] Open an app to the internet on your own domain
- [ ] Get and renew the HTTPS certificates automatically
- [ ] Update an app without taking it offline
- [ ] Open and close a port that is not for a website, such as the one of a database, without restarting the app

### Phase 3: GitOps and builds

- [ ] Deploy an app from a Git repository, which describes it in a file
- [ ] Notice a new version in the repository, and go back to an older one
- [ ] Build the image of an app from its Dockerfile, on the machine that you choose
- [ ] Build for ARM and for x86 from either kind of machine

### Phase 4: Backup

- [ ] Back up and restore the server
- [ ] Back up and restore the data of apps
- [ ] Bring the data of a Docker volume into Nori

### Phase 5: MCP

- [ ] Connect an AI agent straight to Nori through MCP, a standard for tools that AI agents use, within the access that you give it

## Learn more

- [Guide](docs/guide.md) to set Nori up, use it, and keep it running.
- [Contributing](CONTRIBUTING.md) to build and test.
- [Glossary](GLOSSARY.md)
- [Architecture decisions](docs/adr) explaining why Nori works the way it does.
- [Brand](brand)
- [License](LICENSE): AGPL-3.0.
