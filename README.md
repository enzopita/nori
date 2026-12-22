<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/logo/nori-signature-dark.svg">
    <img src="brand/logo/nori-signature-light.svg" width="302" alt="Nori. Stability in motion.">
  </picture>
</p>

# Nori

Nori manages and deploys containerized applications across one or more machines, without root.

**Nori is not usable yet.** It cannot manage apps. All it can do today is start a server, let you sign in to it from the command line, control who can do what, join machines to it, and list the containers that they already have.

## Try it

[Build](#build-and-test) `nori` for your computer: `dist/nori-linux-amd64` or `dist/nori-linux-arm64`. Then start the server. The first start prints an access token, only once:

```sh
nori server
```

In another terminal, sign in with that token and check who you are:

```sh
nori login 127.0.0.1
nori whoami
```

Give each person or tool an access token of its own, with only the permission it needs: `read`, `operate` or `admin`. Each token is shown once, and stops working as soon as you revoke it:

```sh
nori token create assistant --permission read
nori token list
nori token revoke assistant
```

The audit log shows who did what, with which access token and when, including what was denied. Nori offers no way to edit or delete its entries:

```sh
nori audit list
```

Add a machine that is [prepared](#prepare-a-machine):

```sh
nori machine add
```

It prints a command to run on the new machine. The join token in it works once, within one hour. The machine joins with its host name, or with the one that you add to the command with `--name`:

```sh
nori agent --server 100.64.0.1:6674 --join-token nori_...
nori machine list
```

The list shows which machines are online, and when the others were last seen. A machine that loses the network shows as offline within 20 seconds.

The agent opens no port: it connects to the server and stays connected until you stop it. When the network or the server fails, it connects again on its own. To start it again, use `nori agent`, without flags.

Remove a machine, and it loses access at once. Its containers stay as they are. To join it again, add it again:

```sh
nori machine remove web
```

See the containers of every machine in one list, including the stopped ones, or only those of one machine:

```sh
nori container list
nori container list --machine web
```

Nori did not create any of them, so it marks them all as unmanaged, and never changes them. It sees only the containers of the user that runs the agent, `nori`, and not those of root or of other users. When a machine does not answer, the list still shows the containers of the others, and a warning names the one that is missing.

The server listens only on `127.0.0.1`. To reach it from another computer, give it an address in a private network, such as Tailscale or WireGuard: `nori server --listen 100.64.0.1:6674`.

Every command answers in JSON with `--json`. The server describes its API in `/api/openapi.json`, which needs an access token.

## Prepare a machine

A machine needs Debian 13 or Ubuntu 26.04, with systemd. Copy [`prepare-machine.sh`](scripts/prepare-machine.sh) and `nori` to it, and run the script once, with root. It shows what it will change, and asks before it changes anything:

```sh
sudo install nori-linux-amd64 /usr/local/bin/nori
sudo sh prepare-machine.sh
```

It installs Podman and creates the user `nori`, which runs everything from then on, without root. Check the machine at any time, as that user:

```sh
sudo -iu nori nori doctor
```

`nori doctor` changes nothing. When something is missing, it says why Nori needs it and which command solves it, and exits with 6. Running the script again repairs the machine too, and changes only what is missing.

If `nori` already has containers, volumes or images, the script does not touch its range of user IDs, because their files belong to it. It stops and says what you can do.

## Build and test

Install [mise](https://mise.jdx.dev), which brings the right versions of the other tools. Then:

```sh
mise install
mise run build   # static binaries for Linux, in dist/
mise run test
mise run test:race   # the same tests, on a nori that stops at a data race
mise run test:memory   # whether an idle server and agent stay within the memory budget
mise run test:machines   # on new virtual machines
mise run lint
```

`mise install` also turns on the Git hooks in `.githooks`. They refuse a commit that fails the lint, and a push that fails the lint or the tests. CI runs the same checks on every push, unless the same code already passed.

The build works from any system. The tests need Linux, so on Windows run them in WSL. They build the real `nori` command and run it the way a person would. Some need `unshare`, `nsenter` and `ip` to create a network of their own, and are skipped where that is not allowed.

`test:memory` measures the binary that `mise run build` makes, and fails when an idle server or agent is above its limit. The limits are at the top of `test/memory_test.go`. The summary of each run of CI shows both values.

`mise run test:machines` runs on any system with [Multipass](https://multipass.run), Windows included. It creates a Debian 13 and an Ubuntu 26.04 virtual machine, tests there what needs a whole machine, and deletes them, even when a test fails. It never touches a virtual machine that it did not create.

## Learn more

- [Glossary](GLOSSARY.md): what each term means
- [Decisions](docs/adr): why Nori works the way it does
- [Brand](brand): the logo, the colors and how to use them

## License

[AGPL-3.0](LICENSE)
