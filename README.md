<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/logo/nori-signature-dark.svg">
    <img src="brand/logo/nori-signature-light.svg" width="302" alt="Nori. Stability in motion.">
  </picture>
</p>

# Nori

Nori manages and deploys containerized applications across one or more machines, without root.

**Nori cannot manage apps yet.** What it can do today is show you what you already have. A server and its agents run as services on your machines, without root, and start with them. From the command line, you see every machine and its containers, control who can do what, and read who did it. Nori changes none of your containers.

## Set it up

You need one or more Linux machines with systemd, whose system offers Podman 5.4 or later. Nori is tested on Debian 13, Ubuntu 26.04 and Fedora 45. The script and the commands below also know openSUSE, Arch Linux, and the systems that derive from any of these, such as AlmaLinux and Linux Mint.

To reach each other, the machines need a network. A private one, such as Tailscale or WireGuard, is safer than the internet, and the address below is of such a network.

### 1. Prepare each machine

[Build](#build-and-test) `nori` for the machine: `dist/nori-linux-amd64` or `dist/nori-linux-arm64`. Copy it there with [`prepare-machine.sh`](scripts/prepare-machine.sh), and run the script once, with root. It shows what it will change, and asks before it changes anything:

```sh
sudo install nori-linux-amd64 /usr/bin/nori
sudo sh prepare-machine.sh
```

It installs Podman and creates the user `nori`, which runs everything from then on, without root. Check the machine at any time, as that user:

```sh
sudo -iu nori nori doctor
```

`nori doctor` changes nothing. When something is missing, it says why Nori needs it and which command of your system solves it, and exits with 6. Running the script again repairs the machine too, and changes only what is missing.

The script changes nothing on a system that it does not know, or that only offers a Podman that is too old. To prepare another system yourself, create the user `nori`, and solve what `nori doctor` finds.

If `nori` already has containers, volumes or images, the script does not touch its range of user IDs, because their files belong to it. It stops and says what you can do.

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

### 5. See your containers

```sh
nori machine list
nori container list
```

## Use it

The list of machines shows which ones are online, and when the others were last seen. A machine that loses the network shows as offline within 20 seconds, and comes back on its own.

The list of containers has those of every machine, including the stopped ones, or only those of one machine with `--machine web`. Nori did not create any of them, so it marks them all as unmanaged, and never changes them. It sees only the containers of the user `nori`, and not those of root or of other users. When a machine does not answer, the list still shows the containers of the others, and a warning names the one that is missing.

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

A new access token can have the name of one that was revoked. The token ID, which `nori token list` also shows, tells them apart. When someone that the server does not accept keeps trying, the log has the first attempt at once, and then one entry per hour that says how many more there were.

Remove a machine, and it loses access at once. Its containers stay as they are. To join it again, add it again:

```sh
nori machine remove web
```

Every command answers in JSON with `--json`.

### From another tool

Another tool can use the API of the server, as `nori` does. `/api/openapi.json` describes it, and needs an access token like the rest.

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

This works at every address of the machine where the server listens. If a tool uses a name, or an address that belongs to something in front of the machine, such as a NAT, tell the server, as the user `nori`:

```sh
nori server install --host nori.example.com
```

To add another one later, give all of them again, each with its own `--host`, because they replace the ones before. The rest stays as you chose it.

## Keep it running

The server is the service `nori-server`, and the agent of each machine is `nori-agent`. They belong to the systemd of the user `nori`. They start with the machine, with nobody logged in, and again if they fail. Your containers do not depend on them, and go on while they stop, start or change.

Read their logs, which never have a token or a key:

```sh
sudo -iu nori journalctl --user --unit nori-server
```

Stop, start or look at them as a user who can use sudo, and name only the ones that the machine has:

```sh
sudo systemctl --user --machine nori@.host status nori-server nori-agent
```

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

## Build and test

Install [mise](https://mise.jdx.dev), which brings the right versions of the other tools. Then:

```sh
mise install
mise run build   # static binaries for Linux, in dist/
mise run test
mise run test:race   # the same tests, on a nori that stops at a data race
mise run test:memory   # whether an idle server and agent stay within the memory budget
mise run test:machines   # on new virtual machines
mise run vulnerabilities   # known ones that Nori reaches, in Go and in the modules
mise run lint
```

`mise install` also turns on the Git hooks in `.githooks`. They refuse a commit that fails the lint, and a push that fails the lint or the tests. CI runs the same checks on every push, unless the same code already passed. It also looks for vulnerabilities every day, because a new one can appear in code that did not change.

The build works from any system. The tests need Linux, so on Windows run them in WSL. They build the real `nori` command and run it the way a person would. They install no service on your computer, because a stand-in takes the place of systemd. Some need `curl`, or `unshare`, `nsenter` and `ip` to create a network of their own, and are skipped where those are missing or not allowed.

`test:memory` measures the binary that `mise run build` makes, and fails when an idle server or agent is above its limit. The limits are at the top of `test/memory_test.go`. The summary of a run of CI shows both values, except when the run skips the checks because the same code already passed.

`mise run test:machines` runs on any system with [Multipass](https://multipass.run), Windows included. It creates a virtual machine with Debian 13, one with Ubuntu 26.04 and one with Fedora 45, each with 1 vCPU and 1 GB, uses Nori on them with real services, restarts and Podman, and deletes them, even when a test fails. It never touches a virtual machine that it did not create.

## Learn more

- [Glossary](GLOSSARY.md): what each term means
- [Decisions](docs/adr): why Nori works the way it does
- [Brand](brand): the logo, the colors and how to use them

## License

[AGPL-3.0](LICENSE)
