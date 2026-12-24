# Guide

How to set up Nori on your machines, use it, and keep it running.

## Set it up

You need one or more Linux machines whose system has systemd 254 or later, and offers Podman 5.4 or later. Nori is tested on Debian 13, Ubuntu 26.04 and Fedora 45. The script and the commands below also know openSUSE, Arch Linux, and the systems that derive from any of these, such as AlmaLinux and Linux Mint.

To reach each other, the machines need a network. A private one, such as Tailscale or WireGuard, is safer than the internet, and the address below is of such a network.

### 1. Prepare each machine

[Build](../CONTRIBUTING.md#build-and-test) `nori` for the machine: `dist/nori-linux-amd64` or `dist/nori-linux-arm64`. Copy it there with [`prepare-machine.sh`](../scripts/prepare-machine.sh), and run the script once, with root. It shows what it will change, and asks before it changes anything:

```sh
sudo install nori-linux-amd64 /usr/bin/nori
sudo sh prepare-machine.sh
```

It installs Podman and creates the user `nori`, which runs everything from then on, without root. Check the machine at any time, as that user:

```sh
sudo -iu nori nori doctor
```

Nori checks that Podman can list containers and writes a line to the journal to check that it can read it back. Podman may initialize its storage on first use. A successful check does not verify all your data. If a check fails, Nori explains what to do next and exits with 6. Then run it again: Nori does not show a failure that may only be a consequence of another one. When something is missing on the machine, running the script again solves it too, and changes only that.

The script changes nothing on a system that it does not know, or that only offers a Podman that is too old. To prepare another system yourself, create the user `nori` as a regular one, because the journal does not show a system user its own lines, and solve what `nori doctor` finds.

If `nori` already has containers, volumes or images, the script does not touch its range of user IDs, because their files belong to it. It stops and says what you can do.

In tests on Fedora 45 with Btrfs, an abrupt restart sometimes left Podman's database damaged. Use a clean shutdown and keep verified backups on separate storage. Changing Podman's database to WAL did not prevent this in our tests.

### 2. Install the server on one of them

Become the user `nori` with `sudo -iu nori`, and install the server with the address of this machine in your network:

```sh
nori server install --listen 100.64.0.1:6674
```

It prints your access token, only once. Without `--listen`, the server listens only on `127.0.0.1`, and other machines cannot reach it. Choose an address that stays the same, because each machine that you add remembers it.

### 3. Sign in

Sign in with that token on the same machine, or on any other computer in the network that has `nori`, and check who you are:

```sh
nori login 100.64.0.1
nori whoami
```

### 4. Add each machine

This includes the one where the server runs, if you want to see its containers:

```sh
nori machine add
```

It prints a command. On the new machine, become the user `nori` with `sudo -iu nori`, and run it there:

```sh
nori agent install --server 100.64.0.1:6674 --join-token nori_...
```

The join token works once, within one hour. The machine joins with its host name, or with the one that you add to the command with `--name`. The agent opens no port: it connects to the server and stays connected.

### 5. Create your first app

An app belongs to a project, so create one first:

```sh
nori machine list
nori project create blog
nori app create blog/web --image nginx:1.29 --machine web --port 80
nori app list
```

It answers only on its own machine. The command prints how to [open it from your computer](#open-an-app-from-your-computer).

## Use it

The list of machines shows which ones are online, and when the others were last seen. A machine that loses the network shows as offline within 20 seconds, and comes back on its own.

The list of containers has those of every machine, including the stopped ones, or only those of one machine with `--machine web`. It says which app each one belongs to. The others are unmanaged. Nori leaves them alone. If you run containers as the user `nori`, leave names of the form `nori-app-<id>` to Nori. The ID is the one in `nori app show <project>/<app> --json`. If you give another container that exact name, starting or stopping the unit can delete it, even during a reboot while the agent is off. A container named just `web` is safe from an app named `blog/web`. It sees only the containers of the user `nori`, and not those of root or of other users. When a machine does not answer, the list still shows the containers of the others, and a warning names the one that is missing.

A project is for apps that belong together, such as a site and its database. An administrator of the installation creates one, and everyone sees the ones that their access token covers:

```sh
nori project create blog
nori project list
nori project show blog
```

The name of a project has up to 63 characters: lowercase letters, digits, `-` and `_`, starting with a letter or a digit. Each project has its own range of 65,536 user IDs, the same on every machine, which keeps its apps apart from the ones of other projects. That is why there can be at most 256 projects.

### Apps

An app is one image that runs as one container on one machine. Creating one needs `admin` over its project:

```sh
nori app create blog/web --image nginx:1.29
```

If you have more than one machine, choose one with `--machine`. The name of the image works as in Docker, and `nori app show blog/web` has the exact version that the app runs. An image that does not exist, or that has no version for the architecture of the machine, is refused.

Give the app variables with `--variable`, or `-e`, once for each one:

```sh
nori app create blog/web --image nginx:1.29 -e TZ=America/Sao_Paulo -e 'GREETING=Hello, "world"'
```

The app receives each value exactly as you wrote it, also with quotes, `%`, `$` or several lines. Only `${` is different, because it is for [secrets](#secrets): write `$${` where the app has to receive `${`, between single quotes so that your shell does not change it. A name has up to 255 letters, digits, `_`, `.` and `-`, and starts with a letter or `_`. A variable can have 128 KiB with its name, because Linux starts no program with a larger one. All of them together can have 1 MiB, and an app can have 1000.

Do not write a password in a variable: `nori app show` prints them to everyone who can read the project, and your shell can keep the command in its history. Use a secret.

How the app runs is up to you too. The names are the ones of Docker, and `nori app create --help` has them all:

```sh
nori app create blog/web --image nginx:1.29 --memory 512m --cpus 1.5 --read-only --tmpfs /var/cache/nginx:size=64m
nori app create blog/job --image alpine:3.22 --user 1000:1000 --stop-timeout 1m30s -- sleep infinity
```

What follows `--` is the command, with one argument in each word: no shell reads it, unless the command is one. `--entrypoint` takes the place of the program of the image, and then the app does not run the command of the image either. Each argument reaches the app exactly as you wrote it, except that `${` is for [secrets](#secrets) and `$${` is `${`, as in a variable. The entrypoint and the command can have 128 KiB together.

Give the app config files of your computer with `--file`, once for each one, with the place in the app after the colon:

```sh
nori app create blog/web --image nginx:1.29 --file ./nginx.conf:/etc/nginx/nginx.conf
```

The app can read the file and not change it, and reads exactly what you wrote: nothing is replaced inside it, not even `${`. A file that you can run is one that the app can run too. It has to be text in UTF-8, with at most 256 KiB, and an app can have 1 MiB of them. The file becomes part of the app, so changing the one on your computer later does nothing. Do not put a password in it: like the variables, everyone who can read the project can read it with `nori app show --json`.

An option that Nori does not know, or a value that makes no sense, is refused before anything changes. So is a limit that the machine cannot apply, which Podman would ignore without a word: `--memory`, `--cpus` and `--processes` need what `nori doctor` checks, and `--ulimit` cannot give more than the user `nori` has. With `--read-only`, the app can still write in memory: in the folders of `--tmpfs`, and in `/tmp`, `/var/tmp`, `/run` and `/dev/shm`. When the whole machine stops, an app has only as long as systemd gives to all of them, even if its `--stop-timeout` is longer.

An app has the capabilities of Linux that Podman gives by default, and none of its programs can gain more privileges than the app started with. `--add-capability` and `--drop-capability` give it more or less, and `--gain-new-privileges` lets a program such as `sudo` work:

```sh
nori app create blog/job --image alpine:3.22 --drop-capability ALL -- sleep infinity
nori app change blog/web --add-capability NET_ADMIN --gain-new-privileges
```

More than the usual capabilities, or new privileges, relaxes a protection, which puts every project of the machine at risk. So it needs `admin` over the whole installation, again on each new revision of the app: also when you only name another image, ask for the newest version of the one that it has, or go back to a revision that had it. Whoever has `admin` only over the project can still change the app by putting the protections back in the same change, with `--remove-capability NET_ADMIN` and `--gain-new-privileges=false`. Starting, stopping, restarting, [applying again](#an-app-that-is-not-as-nori-recorded-it) and removing the app need the same as for any other. If a change fails, Nori still goes back to such a revision by itself. No option opens the network of a project to others, or changes its range of user IDs.

The command shows what happens, and ends when the app is ready, which is when its [health check](#health-checks) passes. An app without one is ready once it ran for 10 seconds in a row. An app that ends before that starts again, as below, and has 2 minutes to become ready, or as long as you say with `--ready-timeout 5m`. If it does not, it is `failed` and stays stopped, and the command says how to read what it wrote. Nori waits up to 15 minutes for the first start so Podman can prepare the files. The readiness limit starts when that attempt succeeds, fails or the wait expires. It includes every later attempt and the waits between attempts, and never starts over. If an interruption makes it impossible to tell when the first attempt ended, Nori counts from when it began. Time while the machine is off counts. When the agent comes back, it checks whether the app is ready before it reports a timeout. If the machine restarts while Nori is going back, the previous revision gets its own full limit from when the user's systemd starts again.

Creating an app is an operation, which goes on even if you close the terminal or the connection fails. Ctrl+C stops only the watching, and `--no-wait` does not watch at all. Both print how to follow the operation, which anyone who can read the project can do:

```sh
nori operation watch <id>
nori operation show <id>
```

The machine finishes an operation on its own, also while the connection or the server fails, and the server has the result once both are back. After a restart the agent asks the server before continuing. If it cannot reach the server and a replacement already interrupted a running app, it can finish that replacement or go back on its own. Once an operation stopped an app, or goes on after an interruption, it does not end because systemd, Podman or the disk fails. A change that nothing interrupted goes back at once. Otherwise, the operation tries again every few seconds, and `nori operation show` says why it waits. If it cannot go on for 15 minutes, a change goes back, and any other operation ends as `failed` with that reason. While the server cannot ask the machine, the result is `unknown`, and a command that follows the operation exits with 10. It may be working, so do not repeat it: follow it again later. An operation that the machine never began ends as `failed`, changed nothing, and never happens later. If the machine gives a result that the server cannot accept, the operation ends as `abandoned`, because nobody can know what happened, and the log of the server says what is wrong with it.

While the image is still downloading, or while the app waits for [others that it needs](#apps-that-need-others), you can cancel the operation, with the permission that starting it needs:

```sh
nori operation cancel <id>
```

Nothing of a new app stays, and its name and its ports are free again. An app that you were changing or restarting goes on as it was, without an interruption, and one that you were starting stays stopped. Once Nori begins to change the container, or a stopped app, it is too late: the command exits with 8, and the operation goes on. Stopping and removing an app, and deleting a volume, neither download nor wait, so there is almost never time to cancel them. If the machine does not answer, the command exits with 10. The machine is told once it is back, and does not go on with what it had not begun. While Nori checks a start, wait for it to finish before you stop the app. The default readiness limit is two minutes. You can set it with `--ready-timeout`.

The name of an app follows the rule of the names of projects, but it cannot be `localhost` or a number, because it is also a host name: the apps of a project on the same machine reach each other by name, such as `http://web`. They reach nothing of another project, neither by name nor by address.

`nori app list` shows the apps of every machine. The state comes from the machine at that moment, so it is `unknown` while the machine is offline. If the agent answers but Podman cannot list containers, Nori shows why beside each affected state. An app whose current state cannot be checked is `unknown`. A machine that is offline refuses a new app at once, and nothing happens later when it comes back.

Change several options of an app at once, with a single interruption. It needs `admin` over its project, and what you do not name stays as it is:

```sh
nori app change blog/web --image nginx:1.30 -e LEVEL=debug --remove-variable TZ
```

The machine downloads the image and prepares everything before it stops the app, so a download that fails changes nothing. If the app then does not become ready, Nori goes back once to what it had, by itself, and the command exits with 7. Going back restores the configuration and image using current secret values. It never restores data: what the new version wrote or converted stays as it left it. If the app does not become ready after that either, its machine goes on starting it. If the machine cannot even give the app back what it had, the command says so, and `nori app apply` does it once the machine works again. To stay with the change instead of going back, set `--stay-after-failure`, and `--stay-after-failure=false` undoes that. The app keeps both this option and its `--ready-timeout` for the changes to come.

The options of how the app runs change in the same way, and what follows `--` is its new command. An empty value takes an option out, `--init=false` turns one off, and an option that you can repeat changes only what has the same name in the app:

```sh
nori app change blog/web --memory "" --file ./nginx.conf:/etc/nginx/nginx.conf --remove-tmpfs /var/cache/nginx
```

The app has its config files as they were when you gave them, so give a file again after you change it. Going back brings back the ones from before too.

The app keeps the exact version of its image until you name another image or ask for the newest version, also when the registry has a newer one with the same tag. Nori asks the registry on each change whether the project can still have the image, so a change needs the registry, even if it names no image. A stopped app is changed without being started, so nobody knows yet whether the change works. The same options again change nothing, and restart nothing.

To give the app the version that its tag has now, and change nothing else:

```sh
nori app update-image blog/web
```

If the app has that version already, nothing changes, and the command says so. Otherwise, it ends as any change does.

Each change that stays makes a revision, with a number. Everyone who can read the project can see who made each one, when and how, whether the app became ready with it, and what it changed. Nori keeps them until the app is removed:

```sh
nori app revision list blog/web
nori app revision show blog/web 3
nori app revision compare blog/web 3 5
```

Without a second revision, `compare` uses the current one.

To undo a change that worked and turned out to be wrong, go back to the revision that you want:

```sh
nori app go-back blog/web 3
```

The app gets the options, the config files, the volumes and the exact version of the image that it had then, as a new revision, so you can come back in the same way. It ends as any change does, and it does not touch data either: a volume has what the app wrote in it since. Going back is refused if one of those volumes, or a secret that it used, was deleted, also if a new one has the same name. It is also refused if something else has a port that you had chosen, or if the app cannot wait anymore for an app that it depended on then. The answer says which one.

The images of the current and of the previous revision stay on the machine, also while the app is stopped, so going back once does not need the registry. Going back further can need it. If neither the machine nor the registry has the image anymore, nothing changes, and the command says why. Nori deletes an older image once no app of the machine has it in one of those two revisions. It never deletes one that was there before, that has another name, or that a container of yours uses.

When Nori prepares an image and Podman cannot read it, Nori tries to download that version again if it can safely remove the damaged copy. Starting or restarting an app and running an unchanged job use the local image. If Nori says it cannot read the image, check `nori app show blog/web` for changes you want to keep, then run `nori app apply blog/web`. This restores the recorded configuration and current secrets. It may need the registry, but it keeps the exact image version even if the tag moved. A stopped app stays stopped and a job does not run. After a successful repair, use `nori app start blog/web` for a stopped app or `nori app run blog/migrate` for a job you intend to run again. A loss of power during a download can leave files of an image empty or missing without Podman noticing it, so the next download first deletes all that was left, with every layer that no image has. If you did something with the image that keeps Nori from deleting it, as above, the operation fails, and says how to delete it yourself.

By default, the command uses the revision it reads when it starts. To act on an earlier read, keep `id` and `revision.number` from `nori app show blog/web --json`. For example, if they were `abcdefgh2345` and `4`, run `nori app update-image blog/web --if-revision abcdefgh2345:4`. You can also use this option with `app change`, `app go-back` and `app remove`. If either part changed, the command exits with 8 and the code `revision-changed`. With `--if-revision`, removal stops on a mismatch without asking again.

If the agent or the machine stops while a change or a restart has the app stopped, the agent finishes it, or goes back, as soon as it runs again. If it cannot connect to the server, it does not wait for it.

Starting, stopping and restarting an app need `operate` over its project, and removing one needs `admin`:

```sh
nori app stop blog/web
nori app start blog/web
nori app restart blog/web
nori app remove blog/web
```

An app that you stopped stays stopped until someone starts it, also when its machine starts again. Starting and restarting end when the app is ready, as creating does. If it does not become ready in time, they fail, and the machine goes on starting the app until it works or you stop it.

Removing an app removes its container and what Nori created for it, except its volumes, which stay with their data. An image that Nori downloaded goes too, unless another app or a container of yours has it. Other containers stay unless you gave one the exact name reserved for this app. It asks first, and in a script it needs `--yes`. If someone changed the app since you were asked, or another app got the name, nothing is removed, and it asks again. With `--if-revision`, removal stops on a mismatch without asking again. Once the app is removed, another one can have the name and the ports.

An app has one operation at a time. Another one is refused with the code `operation-running` and the ID of the first, so that you can follow it.

An app that ends by itself is `restarting`, and `nori app list` says how many times it failed. The machine starts it again after 1 second, then after about twice as long each time, up to 1 minute. It never gives up, so an app comes back by itself after a database that it needs does. You can also give apps [an order](#apps-that-need-others). Once the app ran for 10 minutes in a row, the count and the wait start over. `nori app start` tries again at once, and `nori app stop` ends the attempts.

Read what an app wrote to its standard output and to its standard error, and follow what it writes from now on:

```sh
nori app logs blog/web
nori app logs blog/web --since 10m --lines 1000
nori app logs blog/web --follow
```

One answer has at most 1,000 lines and 256 KiB, and says when there is more. Following has no time limit. It ends when you press Ctrl+C, when the app is removed, when the access token is revoked, when the machine goes offline, or when nothing reads the output of the command for too long.

Each configuration that an app had is a revision, and the lines remember which one wrote them. Read those of only one with `--revision`. A change that did not work and went back made no revision, so read what the app wrote with it by the ID of the operation, with `--operation`. The error of the change and `nori operation show` have the whole command.

The logs stay in the journal of the machine, also after it restarts, for as long as the settings of its system say. The server has no copy, so you cannot read them while the machine is offline. If the machine cannot read its journal, the command says so, and `nori doctor` there says how to solve it. What could control your terminal is replaced, and `--json` has each line exactly as the app wrote it. If a line is not UTF-8, it has the bytes in `base64`.

Everyone whose access token covers the project can read them, also with `read`. An app can write a secret to its own log, such as a password in an error, so look at what your app writes before you give someone access.

An app starts with its machine, also when the server and the agent are stopped. Do not change its network or the service `nori-shared-network`, which keeps the apps connected, by hand. If you change the app itself, [Nori shows it](#an-app-that-is-not-as-nori-recorded-it). Apps always use nftables, which the isolation of projects needs, even if the configuration of Podman on the machine says iptables. If a machine still has something of a project that was removed, a new project that got the same range of user IDs is refused there, and the error names what to remove.

### Open an app from your computer

Nori does not publish apps yet. To see one, open a port of it on its own machine, and reach that port with an SSH tunnel:

```sh
nori app create blog/web --image nginx:1.29 --port 80
```

The number is the port where the app listens in its container, over TCP. Nori chooses a free port of the machine, from 20000 to 29999, and the app keeps it for as long as it exists. To choose it yourself, write it first, from 80 on, as in `--port 8080:80`. Repeat `--port` for each port that you need.

The port is open only on `127.0.0.1` of the machine, and no option opens it on another address. So the network does not reach it, and neither do the apps of other projects, but every user and program of that machine does.

The answer, and `nori app show blog/web`, have the command that opens it on another computer. Run it there, leave it running, and open `127.0.0.1:20123` in your browser:

```sh
ssh -N -L 20123:127.0.0.1:20123 web
```

Nori does not know how you sign in to your machines. If `ssh web` does not work on your computer, replace `web` with your user and the address of the machine, as in `you@100.64.0.2`. Any user who can sign in with SSH will do.

A port that something else has is refused before anything changes, and the answer names the app or the container that has it, if your access token covers it. If a program that is not in a container has it, find out which one on the machine:

```sh
sudo ss -ltnp
```

An app keeps its ports until you change or remove it, also while it is stopped, so no other app gets them. If another program takes one meanwhile, the app does not start until the port is free again.

A change can open a port, move one to another port of the machine, and close one, which you name as the app has it:

```sh
nori app change blog/web --port 443 --port 8080:80
nori app change blog/web --remove-port 443
```

If the change does not work and Nori goes back, the app has the ports from before. Once the change works, another app can have the ones that you chose and the app does not use anymore. The ones that Nori chose stay with the app until you remove it, so opening the same port of the app later, or going back to a revision that had it, finds the same address. If a change ends as `abandoned`, nobody knows which ports the machine opens, so the app keeps all of them until a change works.

### Volumes

An app loses what it writes in its container each time that it starts. What has to stay goes in a volume, which you name with the folder of the app:

```sh
nori app create blog/db --image redis:8.2 --volume data:/data
```

Nori creates the volume when an app first names it, empty or with the files that the image has in that folder, and the answer says so. Repeat `--volume` for more folders. The name follows the rule of Docker, with up to 64 characters. It is never a folder of the machine.

A volume belongs to the project, and is on one machine. Other apps of the project on that machine can use it at the same time, with the same option. An app on another machine is refused, and an app of another project cannot read it, even if its volume has the same name.

Many images, such as those of databases, declare the folders where they keep data. If you put neither a volume nor `--tmpfs` in one of them, Nori creates a volume for it, with the names of the app and of the folder, such as `db-data`. So a database keeps its data, even if you did not know that it needs a volume.

A change gives an app more volumes, or another one in the same folder, and takes one out by its folder:

```sh
nori app change blog/db --volume data2:/data --volume files:/files
nori app change blog/db --remove-volume /files
```

What you do not name stays as it is. The volume that Nori created because of the image stays too, also with a new version or with another image, unless you put yours in its folder. If the app does not become ready and goes back, it has the volumes from before again, with whatever the new version wrote in them. The new volumes stay as well, without an app, because the new version may have written there, and the command names them. A volume that an app does not use anymore keeps its data, and `--volume` gives it to an app again.

The list shows where each volume is, which apps use it, and which one used it last if none does now, also if it only had the volume during a change that did not work:

```sh
nori volume list
```

A volume stays until someone deletes it, also when its app is removed. Deleting it needs `admin` over the project. That deletes all the data, and nothing brings it back, so it shows the volume and asks first. In a script, add `--yes`:

```sh
nori volume delete blog/data
```

It is refused while an app uses the volume, even if the app is stopped or still being created. The machine refuses it as well if an app still has the volume there, which can be after a change whose end nobody knows: apply that app again with `nori app apply`, or remove it first. A new volume with the same name is another one, and starts without the old data.

### Health checks

An app that runs does not always work. Give it a command that ends well only if it does, and Nori waits for it before it says that the app is ready:

```sh
nori app change blog/web --health-cmd 'curl --fail http://localhost/' --health-interval 10s
```

The command runs inside the container, with its `/bin/sh`, so the image needs both the shell and the programs that you use. The other options are `--health-timeout`, `--health-retries` and `--health-start-period`, which work as in Docker, and `nori app change --help` has what each one is without you. An app without a check of its own uses the one of its image, if Podman finds one: it does in images in the format of Docker, and not in those in the format of OCI, which has no place for it. `--no-healthcheck` does without both.

The app is then `starting` until its check decides, and after that `healthy` or `unhealthy`. One without a health check is `running`. Nori shows an app that becomes `unhealthy` later, but does not restart it. While Nori waits for an app to become ready, it also runs the command itself, so it can run more often than its interval says.

What a health check prints counts as a log, because it can have a secret too. It is in no error and not in the audit log, and Nori does not show it. Podman keeps the last ones on the machine, for the user `nori`:

```sh
podman inspect --format '{{json .State.Health}}' nori-app-<id>
```

### Apps that need others

If an app needs another one to start, such as its database, say so when you create or change it:

```sh
nori app create blog/web --image ghcr.io/octocat/site:1 --depends-on db=healthy --depends-on cache
nori app change blog/web --depends-on db --remove-dependency cache
```

With `db=healthy`, the app waits until the health check of `db` passes, so `db` needs one. With `db=started`, or only `db`, it waits until the container of `db` runs. Both apps have to be in the same project and on the same machine. Nori refuses an app that depends on itself, on one that does not exist, or on others that already wait for it. Some health checks are in the image, and only the machine finds those out, once it has the image.

Creating, starting, restarting and changing an app, and [applying it again](#an-app-that-is-not-as-nori-recorded-it), then wait until all the others are ready at the same time, each one for as long as it has to become ready. An app that you restart or change goes on running meanwhile, and one that already runs does not wait. While it waits, you can cancel the operation, and the app goes on as it was. If one of the others is stopped, keeps failing or takes too long, the operation fails, says which one it was, and leaves your app as it was. Nori never starts an app because another one needs it: start that one yourself.

What happens to the database later does not touch the app: stopping, restarting or changing `db` leaves `web` running. An app that ends by itself starts again without waiting. When the machine starts, it starts the apps in this order, also while the server and the agent are stopped. It does not wait until the others are healthy then, and it starts the app even if one of them is stopped or fails.

An app that others depend on cannot be removed. The code is `in-use`, and the error names them: remove those first, or take the dependency from them.

### Jobs

An app that runs until it ends, instead of all the time, is a job. Use one for the migration of a database, for example:

```sh
nori app create blog/migrate --image ghcr.io/octocat/site:1 --job --depends-on db=healthy
nori app create blog/web --image ghcr.io/octocat/site:1 --depends-on migrate=ended-well
```

A job runs when you create it, and the command waits until it ends, however long that takes. If it ends with the exit code 0, the job is `finished`. If not, it is `failed`, the command exits with 7, and nothing is repeated or undone: the job stays, so that you can read its log and run it again. Whether an app is a job never changes. A job has no health check and no time to become ready, and nothing undoes its change, so the options about these are refused.

Nori never runs a job by itself, also after its machine, the agent, the server or an app that needs it starts again. Only you do, with `operate`:

```sh
nori app run blog/migrate
nori app change blog/migrate --image ghcr.io/octocat/site:2 --run
```

Without `--run`, a change only gives the job its new configuration for the next time. So do `nori app go-back`, `nori app update-image` and `nori app apply`, which never run a job. While a job runs, you can change the other apps of the project.

With `migrate=ended-well`, an app waits while the job runs, without a time limit. What counts is the last time that the job ran, whichever configuration it had. If it did not end well, the operation on your app fails, and the app stays as it was. When the machine starts, the app starts without looking at its jobs.

You can stop a job that runs with `operate`, also while an operation that you could not cancel holds it:

```sh
nori app stop blog/migrate
```

Only the job stops. An operation that does nothing but run the job ends as `cancelled`, and `nori operation cancel` does the same at any time. The creation or the change of a job goes on to its end, as if the job had not ended well. A job that was running when its machine went down is `failed` too, and the reason says that it was interrupted, because nobody knows how far it got. If you stop it, or if it is interrupted, look at what it left before you run it again.

Each time that a job runs has a log of its own. `nori app show blog/migrate` prints the command that reads the last one, and `--revision` has every time that the job ran with one configuration, up to the last 1,000:

```sh
nori app logs blog/migrate --operation <id>
```

### Secrets

A secret is a password, a key or a token that the apps of a project use by its name. Storing one needs `admin` over the project. `nori` asks for the value without showing it:

```sh
nori secret create blog/DB_PASSWORD
nori app create blog/web --image ghcr.io/octocat/site:1 -e 'DB_URL=postgres://blog:${DB_PASSWORD}@db/blog'
```

The app receives the value in the place of `${DB_PASSWORD}`, exactly as it is. Nori does not encode it, so a password with an `@` or a `/` breaks an address like this one. Use single quotes, or your shell replaces `${DB_PASSWORD}` before `nori` sees it. A name that the project does not have is refused before anything changes, and so is any other use of `${`.

In a script, send the value through the standard input: `nori secret create blog/TLS_KEY <key.pem`. A value of one line loses the line break at its end, which `echo` and most editors add. A value of several lines, such as a private key, stays exactly as it is. A secret is a text in UTF-8 of up to 256 KiB, and its name has up to 255 letters, digits and `_`, and starts with a letter or `_`.

The server can also make the value, of 32 letters and digits. Nobody sees it, unless you add `--show`, which prints it only this once:

```sh
nori secret create blog/DB_PASSWORD --generate
```

For a program that reads a password, a key or a certificate from a file, give it the whole secret as one, with the user, the group and the mode that the program needs. Without them, the file is of root, and every user of the app can read it:

```sh
nori app create blog/db --image ghcr.io/octocat/db:1 -e PASSWORD_FILE=/run/secrets/password \
  --secret-file DB_PASSWORD:/run/secrets/password \
  --secret-file TLS_KEY:/run/secrets/tls.key:user=999,group=999,mode=0400
```

The user and the group are the numbers that they have in the image. An app can have 100 of these files, with 1 MiB together. A secret that is too large for a variable fits in a file. `nori app change` replaces the file that has the same path, and removes one with `--remove-secret-file /run/secrets/password`.

The command, the entrypoint and a [health check](#health-checks) can have `${DB_PASSWORD}` too, but every user of the machine then sees the value, in the list of the programs that run. `nori` warns you before it creates or changes an app that does this, updates its image, or takes it back to a revision that does this. Give the app the secret in a variable or in a file instead, if its program can read it from there.

The name of the program that the app runs cannot have a secret, because Podman writes that name in the logs if the program cannot run. If the image has no entrypoint, the command begins with that name. Nori then finds out after it downloads the image, before anything changes. This rule also applies to jobs, and to the program of a health check. The arguments of these programs can have a secret. A command also cannot have a secret with a character that systemd does not take, such as U+0080, and then nothing changes.

`nori secret list` shows which apps use each secret and when it changed, and needs only `read`. A secret that an app or an operation uses cannot be deleted, and storing one whose name exists is refused:

```sh
nori secret list blog
nori secret delete blog/DB_PASSWORD
```

A new secret with the name of a deleted one is another secret. To give a secret another value, [replace it](#replacing-a-secret).

The server keeps secrets encrypted, and no command and no answer of the API shows one again. The data of the server reveals none without its key, `nori.key`. If that key or the database is damaged, an operation that needs a secret waits, and `nori operation show` says why. Then cancel the operation and [replace the secret](#replacing-a-secret).

This has limits:

- On the machine of the app, Podman keeps the secrets. They are neither in the units nor in what `podman inspect` shows of the app, unless its entrypoint, its command or its health check has them, but whoever can act as the user `nori` there can read them, because the apps need them.
- An app can write a secret to its own log.
- The journal of the machine keeps the arguments of the programs that write to it. So the Podman that starts an app with a secret in its entrypoint, its command or its health check writes nothing there. Its errors are copied there without the secret when the app stops, or does not start. The Podman that runs the health check later does write there, but its arguments have no secret. If the program of the check cannot run, some versions write its name, which is why that name cannot have one.
- Whoever can create an app can make it reveal the secrets of the project. That is why it needs `admin`.

### Replacing a secret

Give a secret another value, in every app that uses it. It needs `admin` over the project:

```sh
nori secret replace blog/DB_PASSWORD
nori secret replace blog/DB_PASSWORD --generate --show
nori secret replace blog/TLS_KEY --yes <key.pem
```

`nori` asks for the new value as `nori secret create` does, shows the apps that use the secret, and asks before it changes anything. In a script, add `--yes`. If another app starts using the secret before you answer, or someone replaces it, nothing changes, and it asks again. With `--yes`, the code is `revision-changed`.

**This does not change the password inside a database**, or in any other service that checks it. Change it there too, or the apps cannot connect.

The apps that run get a new container with the new value, each one after the [others that it needs](#apps-that-need-others). The ones that are stopped get it the next time that they start, and [jobs](#jobs) the next time that they run. Neither starts now. A job that runs now goes on with the value from before, and its machine keeps that value until the job runs again, or someone applies or removes it. In the end, the command says what happened to each app:

| Result | The app |
| --- | --- |
| `updated` | runs with the new value |
| `prepared` | is stopped or a job, and gets the new value once it starts or runs |
| `not-ready` | has the new value, and did not become ready with it. Its machine goes on starting it |
| `outdated` | is not confirmed to have the new value. It has the one from before, or nobody knows, for example because someone [changed it by hand](#an-app-that-is-not-as-nori-recorded-it) |
| `unknown` | nobody knows which value it has, because its machine did not say how it ended |

If an app did not become ready or did not receive the value, the command exits with 7. **Nothing is undone**, because the old password may not work anymore: the secret keeps the new value.

Nori leaves an outdated app as it is, also when the machine starts again. `nori app list`, `nori app show` and `nori secret list` say which ones are outdated. To give an app the new value, [apply it again](#an-app-that-is-not-as-nori-recorded-it):

```sh
nori app apply blog/web
```

While an outdated app is set to run, changing its configuration or image or going back to a different revision stops with `app-outdated`. The existing container stays as it is. If a password leaked, replacing it in Nori alone does not revoke it at the database. Coordinate the change there and apply the app when the new password works. If you need to keep the app from using the old value in the meantime, stop it. Applying a stopped app leaves it stopped.

All the machines of these apps have to be online. If one is not, nothing changes, the error names it, and the command exits with 9. With `--skip-offline`, the apps on those machines become outdated, and the others get the new value.

It is also refused while one of the apps has a running operation, unless that runs a job that already started, or has [drift](#an-app-that-is-not-as-nori-recorded-it). Until the replacement ends, nothing can start using the secret, and a job that uses it cannot run. If a machine stops answering in the middle, the others go on, and the result is `unknown` until it is back. A machine that never began receives nothing later, so its apps are outdated. `nori operation cancel` stops only what did not begin to change its app, and those apps are outdated too.

### An app that is not as Nori recorded it

The unit of an app is in `~/.config/containers/systemd` of the user `nori`, and `systemctl --user` and `podman` work on it, which can help in an emergency. After `sudo -iu nori`, `systemctl --user` works only once you ran `export XDG_RUNTIME_DIR=/run/user/$(id -u)`. Nori notices when an app is not as it recorded it, which is drift:

- someone changed or deleted its unit, or added a file with `systemctl edit` or in the folder of the unit;
- someone changed or deleted one of its config files;
- its container is not the one of its revision, such as after `podman update`;
- someone stopped or started it with `systemctl`. After `podman stop`, systemd starts the app again, so that is not drift;
- an operation ended as `abandoned`, and the machine did more or less of it than the server knows.

`nori app list` says which apps have drift, beside their state, and `nori app show` says what is different. It names an option, a variable or a file, and never shows a value. The same happens to an app of a machine that came back from a backup, if the app changed since.

Nori never corrects drift by itself, also when the agent or the machine starts again. Until someone decides, it refuses to change, start, stop, restart or run the app, to take it back to a revision and to update its image, with the code `drift`, and what was done by hand stays. Removing the app still works. If you change the app to the options that it already has, or take it back to the revision that it has, that succeeds, says what is different, and repairs nothing.

To make the app as Nori recorded it again, apply it again, which needs `operate`:

```sh
nori app show blog/web
nori app apply blog/web
```

That gives the app its current revision with a new container, and loses what is different on the machine: what was changed by hand, or what an abandoned change did. It receives its [secrets](#secrets) again too, with the values of now, also if someone deleted them from Podman. Its volumes stay the same ones, with their data. If the machine does not have one of them anymore, nothing changes, and the error names it. Its ports stay the same ones too. An app that should be stopped stays stopped. To keep a change that someone made by hand, make it with Nori after that.

If the agent stops in the middle of an operation, someone can change the app before it is back. An app that was being applied again loses that change too. While a [secret](#secrets) is replaced, the app stays as that person left it, running or stopped, and is `outdated`: nobody may know which value it has until you apply it again.

### Private images

To use images from a private registry, give the project a credential for it, which needs `admin` over the project. `nori` asks for the password without showing it:

```sh
nori registry add blog ghcr.io --user octocat
nori app create blog/site --image ghcr.io/octocat/site:1
```

In a script, send the password through the standard input, so that it is in no list of processes and no history: `nori registry add blog ghcr.io --user octocat <password.txt`. If the registry has access tokens that can only read, use one of them instead of your password.

The registry is the first part of the name of the image, with its port if it has one, and `docker.io` for an image without that part. A project has one credential for each registry, and only its apps use it. When the password changes, replace it:

```sh
nori registry list blog
nori registry replace blog ghcr.io
nori registry remove blog ghcr.io
```

The server keeps the password encrypted, and no command shows it. A machine receives it only to download an image, in memory, and keeps nothing of it. A download always asks the registry, so another project cannot use a private image just because the machine has it, and what you did with `podman login` on a machine does not count. The apps that exist go on without the credential and without the registry, also when they restart with their machine.

If the image cannot be downloaded, the error says whether the registry refused the credential, the project has none, or the registry does not answer. If the server cannot read a credential anymore, for example because `nori.key` or the database is damaged, an operation that needs it waits, and `nori operation show` says why. It goes on once you replace or remove the credential.

### Remove a project

Removing a project removes all that it has, on each of its machines: the apps, the volumes with their data, the networks, the images that Nori downloaded and nothing else needs, and the secrets and the registry credentials that the server keeps. It needs `admin` over the whole installation. The command shows what the project has, and asks first:

```sh
nori project remove blog
```

Nothing brings the data back, so it asks about the volumes apart. In a script, `--yes` answers only the first question. Without `--delete-volumes` too, a project with volumes is not removed, and the code is `volumes-not-confirmed`. If the project got or lost something since you were asked, nothing is removed, and it asks again. With `--yes`, the code is `revision-changed`.

All the machines of the project have to be online. If one is not, nothing is removed anywhere, the error names it, and the command exits with 9. It is also refused while something of the project has an operation that did not end. And a machine removes nothing if a container that Nori did not create uses the network of the project there.

The removal is one operation, in which each machine has its own part. `nori operation show` says how each part goes. The operation succeeds once every part does. While a machine cannot answer, the result is `unknown`, and its part goes on when it is back. The other machines do not wait for it. Nobody can cancel it, because it stops the apps at once.

`nori project list` has the state of each project. A project is `removing` until something keeps a machine from finishing its part. Then it is `partly-removed`, and has only what is left. Run the same command again: it follows the operation if that did not end, and otherwise goes on with the rest. Nothing can be created or changed in the project anymore, and the code is `operation-running` during the operation, and `project-partly-removed` after it.

The operations of the project and the audit log stay. Another project can then have the name. It is a new one, and access tokens for the old one do not cover it.

### Remove or forget a machine

Remove a machine that you do not need anymore. It loses access at once, and to join again it has to be added again:

```sh
nori machine remove web
```

It does not ask, because nothing is lost: while the machine has an app or a volume, or an operation that did not end, it is not removed. The error names them, the code is `in-use`, and the command exits with 8. Remove them first.

If the machine is broken, or gone for good, nobody can remove what it has. Then forget it, which also works while it is offline:

```sh
nori machine forget web
```

It shows the apps and the volumes that Nori will not manage anymore, and asks first. In a script, add `--yes`. If the machine got or lost something since you were asked, nothing is forgotten, and it asks again. With `--yes`, the code is `revision-changed`. Both commands need `admin` over the whole installation, and the audit log has them.

A forgotten machine loses access at once, and its apps and volumes leave their projects. So you can create the apps again on another machine with the same names, delete the secrets that they used, and remove the projects. An operation that the machine did not finish ends as `abandoned`, because nobody will know its result. If it covers other machines too, they go on with their parts. The operations and the audit log keep the ID of everything.

**Nothing is deleted on the machine, and its containers go on running**, with their data, if it is only offline. If it joins again, it is a new machine without apps or volumes, and `nori container list` shows what it still has as unmanaged. Nori does not touch any of it. A new app of the same project shares the network with the old ones, starts with volumes of its own, and the project cannot be removed until the old ones are gone from the machine. A new project that got the user IDs of an old one cannot have apps there either. In both cases, the error names what is in the way.

To stop an app that a forgotten machine still has, and to keep it from starting again, run this on the machine as the user `nori`, with the name that the list of containers shows:

```sh
export XDG_RUNTIME_DIR=/run/user/$(id -u)
systemctl --user stop nori-app-2cgli3qmgtzx
rm ~/.config/containers/systemd/nori-app-2cgli3qmgtzx.container
systemctl --user daemon-reload
rm -rf ~/.local/share/nori-apps/2cgli3qmgtzx
```

The last command deletes its config files. The machine also keeps the values of its [secrets](#secrets) until you delete them: `podman secret ls` shows them with names that begin with the one of the container, and `podman secret rm` deletes one.

Its data stays in a volume, until you delete that too. `podman volume ls` shows the ones of Nori as `nori-volume-…`, and `podman volume rm` deletes one for good. The network of a project is `nori-project-…`, and `podman network rm` removes it.

### Compose files

Create a project from a Compose file, with all of its apps and jobs on one machine. Nori first shows the plan, which is what it would create, and then asks. Both need `admin` over the whole installation, and the machine to be online:

```sh
nori import ~/umami/docker-compose.yml --project umami
```

Without a path, it takes the Compose file of the folder where you are. The plan has the apps and jobs, their ports, volumes, files and secrets, every choice that Nori made, what is different from Docker, and all that stops the import, at once. Two things are known only after a download: the exact version of each image, and the volumes that it declares.

To change a choice Nori made, run the command again with the option the plan names. Nori makes the whole plan again. Check "Before you import" for details that depend on the files you supplied. `nori import --help` lists the options:

```sh
nori import --without traefik --folder conf=files --not-secret KEYBOARD --port web=8080:80
```

- **What it sends:** the Compose file, the `.env` beside it, and the files that the Compose file mounts or names in `env_file`. `nori` takes them only from the folder of the Compose file, also after following links, with at most 4 MiB in 1000 files. The server opens no file and no address that a Compose file names. So `include`, and an `extends` of another file, stop the import.
- **Values:** they come only from the `.env`, and never from your shell or from the server. In a terminal, `nori import` asks for the ones that are missing, and can create a password where one looks like a secret. Nori skips the password offer if the missing name ends in `_FILE` or supplies an environment variable ending in `_FILE`, ignoring case, because the app may need a file path. Elsewhere, it names them all and exits with 1.
- **Secrets:** a variable becomes one if its name has `PASSWORD`, `PASSWD`, `SECRET`, `TOKEN`, `KEY` or `CREDENTIAL`. Change that with `--secret` and `--not-secret`. If a variable's name ends in `_FILE`, ignoring case, and its value is the exact path of a secret file or configuration file mounted in that service, the name alone does not make it a secret. For example, `POSTGRES_PASSWORD_FILE=/run/secrets/pw` points to the mounted secret `pw`. The plan still hides values from `.env`. The plan never shows the value of a secret, or of anything that comes from the `.env`, also with `--json`: it shows the name, as in `${DB_PASSWORD}`. It does show which options an app gets, and whether each mount is a volume, a file or a folder in memory. If one variable gives several parts of an option, as in `ports: ['${WEB_PORTS}']`, the plan can show which parts those are, but not their values. It can also show that a variable is empty, which can leave an option out, or that its value repeats something that the file has in the same option, such as a capability that is twice in `cap_add`. What a service waits for in `depends_on`, and the names of its `configs` and `secrets`, are always in the plan: if one of them comes from the `.env`, the import stops. The plan points out each secret inside a command or a health check: every user of the machine who can list its processes can read it there, as with Docker.
- **Files and folders:** a file becomes a configuration file, and a folder that is empty or not there becomes a volume. A folder with something in it stops the import until `--folder` says whether it becomes files or a volume. Every volume starts without the data that you have in Docker.
- **Ports:** they open only on `127.0.0.1` of the machine. The plan keeps the port of the file if it is free, and is 80 or more. If not, it shows the new one, and why. Choose a machine port for a service, as in `--port web=8080:80`. Repeat the option for each port. The container port must already appear in the service's ports. A port that you choose has to be free, or the import stops. An app opens each of its ports once, and only over TCP, so a port of UDP stops the import.
- **Images:** the plan shows when Nori uses its own download policy or the machine's matching platform. A service that requires a local image, a build, another platform or a custom host name stops the import. You can leave it out with `--without`. If `platform` is empty after Compose fills in the variables, Nori uses the machine's platform.
- **Protections:** the plan warns about each `cap_add` and `no-new-privileges:false` that gives an app more than the others have. If the `.env` decides it, the plan names the variable, and warns whatever its value is. A service with `privileged: true` or `network_mode: host` stops the import.
- **Health checks:** if the `.env` decides whether a check is off, the plan shows its test in both cases. A secret that only this test uses is then created too, also if no app gets it.
- **Jobs:** a job runs once. A service becomes a job if another service waits for it with `service_completed_successfully` or if `deploy.restart_policy.condition` is `none`. When there is no `deploy.restart_policy`, `restart: "no"` also makes it a job. The plan shows the choice. Change it with `--job` or `--not-job`.

If something stops the import, the command exits with 1 after it shows the plan. With `--json`, the code is `import-stopped`, or `missing-values`.

An import creates exactly the plan that you saw. In a terminal, answer yes. Elsewhere, the command creates nothing, and ends with a mark that stands for the plan. Give it back to create that project, or use `--yes` to create whatever the plan is:

```sh
nori import --plan <mark>
nori import --yes
```

If a file, an option, a value or something on the machine changed since the plan with that mark, also something that the plan does not show, nothing is created. The command exits with 8, and the code is `plan-changed`.

For private images, name each registry and your user there. `nori` asks for the passwords without showing them, and the project keeps the [credentials](#private-images). In a script, the standard input has the password, of one registry:

```sh
nori import --yes --registry ghcr.io=octocat <token.txt
```

- **One operation:** the import goes on if you close the terminal, and `nori operation show` says how each app goes. If Nori or the machine stops, it goes on when they are back.
- **Images first:** the machine downloads every image before anything is created. If one fails, there is no project, no secret and no credential, and the error names the image. If the registry refused it, it also names the option `--registry`.
- **In order:** each app starts after the ones that it waits for. A job ends before the apps that need it start, however long it takes.
- **If an app does not become ready**, or a job does not end well, the others stay. The apps that need it are created without being started, and the import is `failed`. The table says what became of each app. Correct the app, and start the others yourself, or remove the project. The same is true of a job that was running when the machine went down: nobody knows how far it got, and Nori never runs it a second time by itself.
- **To cancel it:** `nori operation cancel <id>`. While the images download, nothing stays. Later, it stops the job that runs and starts nothing else, and what was created stays for you to finish or remove. An app that is already starting goes on until it is ready.

At the end, the table has the exact version of each image, and the volumes that the images declare are listed too.

### Access tokens and the audit log

Give each person or tool an access token of its own, with only the permission it needs: `read`, `operate` or `admin`. Each token is shown once, and stops working as soon as you revoke it:

```sh
nori token create assistant --permission read
nori token list
nori token revoke assistant
```

An access token covers the whole installation, unless you name the projects that it is for. This is how you give a client or a tool access to its projects, without showing that others exist:

```sh
nori token create client --permission admin --project blog --project shop
```

It sees the names and the state of all machines, but only the apps and the containers of its projects, so none of the unmanaged ones. A project that it does not cover is answered as not found, and the audit log has the attempt. Even with `admin`, it cannot create projects, access tokens or machines, remove a project, accept, remove or forget a machine, [relax a protection of an app](#apps), or read the audit log: that needs `admin` over the whole installation. It does not see the range of user IDs of its projects either, because the number of the range can tell that others exist. If you remove a project and create another one with the same name, the access token does not cover the new one. An access token whose list is empty covers nothing.

`nori whoami` and `nori token list` show what an access token covers, and the audit log shows what each one covered at that moment.

The audit log shows who did what, with which access token and when, including what was denied. An operation has two entries with its ID: one when it was accepted, and one with its result. Cancelling it adds another one, of whoever did it. If a change relaxes a protection of an app, or was denied because it does, its entries say which one, and the ones of an import also say in which app. Nori offers no way to edit or delete its entries:

```sh
nori audit list
```

A new access token can have the name of one that was revoked. The token ID, which `nori token list` also shows, tells them apart. When someone that the server does not accept keeps trying, the log has the first attempt at once, and then one entry per hour that says how many more there were.

The server uses one agent of each machine. When a second one connects as the same machine, the server refuses it while the first one answers. It also gives the agent a new number on each connection, and refuses an agent that does not have the last one: it is a copy, or the machine or the server was restored from a backup. `nori machine list` then shows the machine as `offline (old-number)`, the log of the agent says why, and the audit log has the attempt. If you know that this agent is the right one, let it in, with an access token that has `admin` over the whole installation:

```sh
nori machine accept web
```

It shows the reason and asks first. In a script, add `--yes`. The agent goes on trying, so it connects by itself within half a minute, and from then on the server refuses the one that was connected before. After you restore the server from a backup, accept each machine that connected since the backup. A machine that was refused like this does not join again: remove or forget it first.

The server also refuses an agent that has no record of an operation that the server let it begin, or one that is older than what the operation did, and shows the machine as `offline (missing-operation)`. The agent was restored from a backup, its record is damaged, or the connection failed at the very moment in between. Nobody can know what the machine did, so the operation stays `unknown` until you accept the agent, which ends it as `abandoned`. Then look at the app with `nori app show` before you create it again.

Your session has your access token, in `~/.config/nori/session.json`. If other users can read it, each command that uses it warns you, and says how to change that.

Every command answers in JSON with `--json`. There, only `nori login` and `nori whoami` have the warning about your session.

When a command fails, its exit code says what a script can do about it, and `nori --help` lists them. With `--json`, the error also has a `code`, such as `machine-not-found`, which never changes, unlike its text.

If the connection breaks before the answer to a change, the code is `answer-lost`, and `nori` exits with 10: the change may have been made or not. Each change has a key, which the error has too, as `request_key` in JSON. To find out, repeat the same command with the key:

```sh
nori app create blog/web --image nginx:1.29 --request-key <key>
```

It shows what the first command did. If that one did nothing, it does it now, so nothing is ever done twice. The key works for 7 days, with the same access token, and only for the same command: with another argument or option, or another content in the config file of a `--file`, it is refused and nothing changes. Only `--json`, `--yes` and `--no-wait` can differ. An access token, a join token or a secret that the server generated is never shown a second time. If the answer that had it was lost, the command says so, and how to replace it.

An error names the field that is wrong, and never repeats what you wrote there, because it can be a password in the wrong place.

### From another tool

Another tool can use the API of the server, as `nori` does. `/api/openapi.json` describes it, and needs an access token like the rest. Every error has the same `code` as in `nori --json`, and the API refuses a field that it does not know instead of ignoring it.

To change an app, read it, edit its `document`, and send the whole document back: what is not in it goes back to its default. Send also the `id` of the app and the number of the revision that you read. If the app has another one by then, the API changes nothing, and the error `revision-changed` has the current one in `current`. Removing an app needs both too.

First, let the tool verify the server, so that it never sends an access token to another one. The server has a certificate authority of its own, which no system knows. Get it on a computer where you are signed in. `nori` checks that it is the one of your server:

```sh
nori ca > nori-ca.pem
```

Give the tool the whole file, which has two certificates. The first one is for tools that know ML-DSA, whose signatures resist quantum computers, and the second one, with ECDSA, is for the others. A tool that knows ML-DSA is protected from quantum computers only if you give it the first one alone.

Give the tool an access token of its own. For `curl`, keep it in a file that only you can read, and not in the command, which stays in the history of your shell. Create the file, and use an editor to write the line `Authorization: Bearer nori_...` in it:

```sh
install -m 600 /dev/null header.txt
```

Then call the API:

```sh
curl --cacert nori-ca.pem --header @header.txt https://100.64.0.1:6674/api/v1/machines
```

A request that changes something can have a key too, in the header `Request-Key`: up to 64 letters, digits, dots, hyphens and underscores, and another one for each change. If the tool loses the answer, it sends the same request with the same key again. The server then gives the same answer and changes nothing, except for an access token, a join token or a secret that it generated, which only the first answer has. The same key with something else is refused with `request-key-reused`. `GET /api/v1/request-keys/<key>` says what the request did, and answers `request-key-not-found` if it changed nothing. A key belongs to the access token that used it, and lasts 7 days.

```sh
curl --cacert nori-ca.pem --header @header.txt --header 'Request-Key: shop-1' \
  --json '{"name":"shop"}' https://100.64.0.1:6674/api/v1/projects
```

This works at every address of the machine where the server listens. If a tool uses a name, or an address that belongs to something in front of the machine, such as a NAT, tell the server, as the user `nori`:

```sh
nori server install --host nori.example.com
```

To add another one later, give all of them again, each with its own `--host`, because they replace the ones before. The rest stays as you chose it.

The server gives up on a tool that stalls. A request has 10 seconds to arrive as a whole, and the tool has 30 seconds, from when the header of the request arrived, to receive the whole answer. With HTTP/1.1, the connection ends then. With HTTP/2, the request ends, and the connection does after 2 minutes without another one.

Following a log has no such limit. `/api/v1/projects/blog/apps/web/logs/follow` sends one JSON object in each line, and the last one says why it ended, with a `code` such as `too-slow`. The server drops a tool that leaves what it sends unread for 20 seconds, instead of keeping the lines for it, and follows at most 10 logs at the same time. To go on without missing a line, read `/api/v1/projects/blog/apps/web/logs`, and follow again with its `newest` as `after`.

After connecting, the agent waits up to 30 seconds for the server to accept or refuse it. If the server does neither, the agent disconnects and tries again.

### AI agents

An AI agent uses Nori with the same commands as you. Give it an access token of its own. `read` is enough to look at everything in its projects and to find out why an app failed:

```sh
nori token create assistant --permission read --project blog
```

Then print the instructions of your version, in the folder where your AI agent looks for skills. In Claude Code, it is this one:

```sh
mkdir -p ~/.claude/skills/nori
nori skill > ~/.claude/skills/nori/SKILL.md
```

They say to look before changing something, to ask you before deleting something or replacing a secret, to never repeat the value of one, and what to do for each error. Print them again after you update `nori`, because each version has its own.

What protects your apps is the permission of the access token. The instructions only guide the AI agent, and nothing makes it follow them: one with `admin` can remove an app without asking. Even with `read`, it sees the [logs](#apps), where an app can write anything, a secret too.

`nori` uses the session of the user who runs it. If the AI agent runs as you, on a computer where you signed in, it has your permission and not the one of its access token. Run it as another user, or on another computer, and sign in there with its access token.

## Keep it running

The server is the service `nori-server`, and the agent of each machine is `nori-agent`. They belong to the systemd of the user `nori`. They start with the machine, with nobody logged in, and again if they fail. Your apps and containers do not depend on them, and go on while they stop, start or change.

Read their logs, which never have a token or a key:

```sh
sudo -iu nori journalctl --user --unit nori-server
```

Stop, start or look at them as a user who can use sudo, and name only the ones that the machine has:

```sh
sudo systemctl --user --machine nori@.host status nori-server nori-agent
```

Only the user `nori` can read the data of the server, its key, and the data of each agent. If other users can, as after you restore a copy, Nori goes on, but writes a warning to the log, once each time that the server starts, or that the agent starts and connects. The warning has the command that changes it: run the ones with `sudo` as a user who can use it, and the others as `nori`. In WSL, a folder of Windows shows every file as open to everyone and ignores that command, so keep the data in a folder of Linux.

If the first start of the server is cut short, start it again. Once there is data, the server refuses to start without the right key, `nori.key`, and changes nothing.

To update Nori, replace the program and start the services again:

```sh
sudo install nori-linux-amd64 /usr/bin/nori
sudo systemctl --user --machine nori@.host restart nori-server nori-agent
```

To uninstall them, run these as the user `nori`. Each one keeps the data and says where it is, and installing again uses it:

```sh
nori agent uninstall
nori server uninstall
```

To run them only until you press Ctrl+C, use `nori server` and `nori agent`, with the same flags.

### If Podman reports database damage

1. If apps are still running, keep them running long enough to save their data using each app's backup procedure. Pause new writes and changes. A running app may be unable to save. Keep a copy of the error and the machine's logs.
2. Before any repair, arrange a maintenance window. Stop automatic starts and retries, including the agent and the affected user's container units. Stopping the agent alone leaves systemd in charge. Keep them stopped during recovery. Do not start units, move or delete `db.sql`, reset Podman or run `podman volume create`.
3. Preserve a complete offline copy of the affected storage, including the database and its companion files, volumes, container storage, configuration, units and Nori data. Preserve numeric owners, permissions and security labels. Protect the copy as secret data. Work on an isolated copy first.
4. Restore a verified, consistent backup with the original user ID mappings. If you lack one, or if anyone already moved the database or started a unit against a new database, stop here and get help from a Podman administrator. An empty volume list does not mean your data is gone.
5. Before allowing starts, account for every volume, including unused ones, and any containers outside Nori. Check each volume's original name, project and ID range labels, and the original numeric owner and group of its `_data` directory. A new registration can change that owner while leaving the files inside untouched. Never guess ownership or change the whole tree recursively.
6. On the restored copy, run `nori doctor` as the user who runs Nori. Start only apps that should run, one at a time. Check that each app can read old data, save a new record and read it back after a restart. A `running` state alone proves none of this. Keep the original copy until you have verified the recovery.
