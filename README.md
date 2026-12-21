# Nori

Nori manages and deploys containerized applications across one or more machines, without root.

**Nori is not usable yet.** It cannot manage apps or machines. All it can do today is start a server and let you sign in to it from the command line.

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

The server listens only on `127.0.0.1`. To reach it from another computer, give it an address in a private network, such as Tailscale or WireGuard: `nori server --listen 100.64.0.1:6674`.

Every command answers in JSON with `--json`. The server describes its API in `/api/openapi.json`, which needs an access token like the rest of the API.

## Build and test

Install [mise](https://mise.jdx.dev), which brings the right versions of the other tools. Then:

```sh
mise install
mise run build   # static binaries for Linux, in dist/
mise run test
mise run lint
```

The build works from any system. The tests need Linux, so on Windows run them in WSL. They build the real `nori` command and run it the way a person would. Some need `unshare` and `ip` to create a network of their own, and are skipped where that is not allowed.

## Learn more

- [Glossary](GLOSSARY.md): what each term means
- [Decisions](docs/adr): why Nori works the way it does

## License

[AGPL-3.0](LICENSE)
