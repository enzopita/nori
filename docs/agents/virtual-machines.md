# Virtual machines

How to validate behavior between machines on two disposable virtual machines, one Debian 13 and one Ubuntu 26.04, each with 1 vCPU and 1 GB. Multipass creates them on the Windows host, with Hyper-V. WSL has no KVM.

Create machines named `nori-test-*`, and change or delete only those: any other, such as `primary`, belongs to the user.

## Steps

1. **Build** with `mise run build:amd64`, which writes `dist/nori-linux-amd64`.
2. **Create** both machines at the same time, from a directory that Windows can see (`cd /mnt/c`):

   ```sh
   M="/mnt/c/Program Files/Multipass/bin/multipass.exe"
   "$M" launch debian --name nori-test-debian --cpus 1 --memory 1G --disk 8G --cloud-init - < cloud-init.yaml
   "$M" launch 26.04 --name nori-test-ubuntu --cpus 1 --memory 1G --disk 8G --cloud-init - < cloud-init.yaml
   ```

   `cloud-init.yaml` installs the real Podman:

   ```yaml
   #cloud-config
   package_update: true
   packages: [podman]
   ```

3. **Install** `nori` on both, and compare its `sha256sum` with the one of the build.
4. **Run** the change the way a person would, with the server on one machine and an agent on both. Done when every behavior that the change adds or alters between machines was seen, along with the failures it handles: a server or an agent that stops, a machine that restarts, a network that drops.
5. **Delete** both, even after a failure: `"$M" delete --purge nori-test-debian nori-test-ubuntu`. Done when `"$M" list` shows only the machines that were there before.

## Multipass from WSL

- **Send files, not standard input.** `transfer -` cuts a binary short, and `exec ... bash -s` never sees the end of its input. Copy the file or the script to a directory of Windows, `transfer` it by its Windows path (`wslpath -w`), and run it with `exec <machine> -- bash script.sh </dev/null`.
- **Reach a machine only through `multipass exec`.** WSL has no route to the network of the machines, so SSH times out. The machines do reach each other.
- **Write errors to a file and print it.** `exec` can lose what a command writes to standard error.
- **Start what must keep running** with `setsid nohup <command> >out 2>&1 </dev/null &`.
- **Read the address again after a restart**, with `hostname -I`: it can change.
