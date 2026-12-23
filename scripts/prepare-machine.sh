#!/bin/sh
# Prepares a machine to run Nori without root. This is the only part of Nori
# that needs root, and it runs once:
#
#   sudo sh prepare-machine.sh
#
# It shows what it will change and asks before it changes anything. With --yes,
# it does not ask. Running it again changes only what is missing.
set -eu
export LC_ALL=C # some of the programs below answer in the language of the person

user=nori
needed_ids=16777216 # enough for 256 projects
first_port=80
port_setting=/etc/sysctl.d/90-nori.conf
delegate_setting=/etc/systemd/system/user@.service.d/90-nori.conf
journal_setting=/etc/systemd/journald.conf.d/90-nori.conf
needed_podman=5.4
needed_systemd=254

stop() {
  echo "Nothing was changed: $1" >&2
  exit 1
}

confirmed=no
case "$*" in
  '') ;;
  --yes) confirmed=yes ;;
  *) stop 'the only option is --yes, which does not ask before changing the machine' ;;
esac

# A system that derives from another one, such as Linux Mint, names it in ID_LIKE.
family=
for id in $(. /etc/os-release && echo "${ID:-} ${ID_LIKE:-}"); do
  case $id in debian | fedora | suse | arch) family=$id && break ;; esac
done
# If nothing sets the clock yet, clock_package brings clock_service, which does.
case $family in
  debian) packages='podman uidmap passt dbus-user-session' clock_service=systemd-timesyncd clock_package=systemd-timesyncd ;;
  fedora) packages='podman shadow-utils passt' clock_service=chronyd clock_package=chrony ;;
  suse) packages='podman shadow passt' clock_service=chronyd clock_package=chrony ;;
  arch) packages='podman shadow passt' clock_service=systemd-timesyncd clock_package=systemd ;;
  *)
    system=$(. /etc/os-release && echo "${PRETTY_NAME:-${ID:-}}") || system=
    stop "this script prepares Debian, Fedora, openSUSE, Arch Linux and the systems that derive from them, and this one is ${system:-unknown}.
To prepare it yourself, create a user for Nori, run nori doctor as that user, and solve what it finds"
    ;;
esac
[ -d /run/systemd/system ] || stop 'Nori needs systemd, and it does not run on this system'
systemd=$(systemctl --version | awk 'NR == 1 { print $2 }') # such as 257, or 258~rc1
[ "${systemd%%[!0-9]*}" -ge "$needed_systemd" ] || stop "this system has systemd $systemd, and Nori needs $needed_systemd or later, which a newer release of the system has"

[ "$(id -u)" = 0 ] || stop 'preparing a machine needs root. Run: sudo sh prepare-machine.sh'

# What the machine has.

is_installed() {
  case $family in
    debian) [ "$(dpkg-query --show --showformat='${db:Status-Status}' "$1" 2>/dev/null)" = installed ] ;;
    fedora | suse) rpm --query --quiet "$1" ;;
    arch) pacman --query --quiet "$1" >/dev/null 2>&1 ;;
  esac
}
is_too_old() { # whether this version of Podman is, if there is one
  [ -n "$1" ] && [ "$(printf '%s\n' "$needed_podman" "$1" | sort --version-sort | head -n 1)" != "$needed_podman" ]
}
user_exists() { getent passwd "$user" >/dev/null; }
as_user() { runuser --login "$user" --command "$1"; }
clock_says() { timedatectl show --property="$1" --value; }
# Whether each user can read their own lines in the journal, which is only so if it
# is on the disk, with a file for each one.
users_read_journal() {
  settings=$(systemd-analyze cat-config systemd/journald.conf) || return 1
  case $(printf '%s\n' "$settings" | sed -n 's/^SplitMode=//p' | tail -n 1) in '' | uid) ;; *) return 1 ;; esac
  case $(printf '%s\n' "$settings" | sed -n 's/^Storage=//p' | tail -n 1) in
    persistent) ;;
    '' | auto) [ -d /var/log/journal ] ;;
    *) return 1 ;;
  esac
}

# With a wrong clock, the system refuses the packages as not valid yet. A network
# can block the servers that tell the time, so this gives up, and only once.
clock_given_up=no
wait_for_clock() {
  [ "$clock_given_up" = no ] || return 0
  attempts=0
  while [ "$(clock_says NTPSynchronized)" != yes ]; do
    attempts=$((attempts + 1))
    if [ "$attempts" -gt 120 ]; then
      echo 'The clock is still not synchronized. If it is wrong, packages and certificates look invalid.' >&2
      clock_given_up=yes
      return
    fi
    sleep 1
  done
}

# The version of Podman that this system offers now, or nothing if it cannot say.
# Its lists of packages can be old or missing. This gets new ones in a directory
# that it deletes, because the machine does not change before someone confirms.
offered_podman() (
  lists=$(mktemp -d /var/tmp/prepare-machine.XXXXXX) || exit 1 # not in /tmp, which can be in memory
  trap 'rm -rf "$lists"' EXIT
  trap 'exit 1' INT TERM
  case $family in
    debian)
      chmod 755 "$lists" # apt gives up root to download
      mkdir "$lists/apt" # apart from its settings, because apt deletes what it does not know there
      # A clock that is wrong is for later, and what the system does after an
      # update changes it.
      cat >"$lists/apt.conf" <<END
Dir::State::Lists "$lists/apt";
Dir::Cache::pkgcache "";
Dir::Cache::srcpkgcache "";
Acquire::Check-Date "false";
Acquire::Check-Valid-Until "false";
Acquire::Languages "none";
#clear APT::Update::Pre-Invoke;
#clear APT::Update::Post-Invoke;
#clear APT::Update::Post-Invoke-Success;
END
      apt-get --config-file "$lists/apt.conf" --quiet=2 update >&2 &&
        apt-cache --config-file "$lists/apt.conf" policy podman | awk '$1 == "Candidate:" && $2 != "(none)" { print $2 }'
      ;;
    fedora)
      # Before version 5, dnf also keeps a list for the completion of commands,
      # which no setting moves.
      case $(dnf --version) in dnf5*) set -- ;; *) set -- --disableplugin=generate_completion_cache ;; esac
      # The older versions know only the first setting, and the newer ones use the
      # second one for root. The third one is where dnf counts its own uses.
      dnf --quiet --setopt=cachedir="$lists" --setopt=system_cachedir="$lists" --setopt=persistdir="$lists" "$@" \
        repoquery --latest-limit 1 --queryformat '%{version}\n' podman | head -n 1
      ;;
    suse)
      zypper --non-interactive --cache-dir "$lists" refresh >&2 &&
        zypper --non-interactive --cache-dir "$lists" info podman | sed -n 's/^Version *: //p'
      ;;
  esac
)

# How many IDs a file, /etc/subuid or /etc/subgid, gives to the user.
count_ids() {
  if user_exists && [ -e "$1" ]; then
    awk -F: -v name="$user" -v id="$(id -u "$user")" \
      '$1 == name || $1 == id { count += $3 } END { print count + 0 }' "$1"
  else
    echo 0
  fi
}

# The first ID after which there are enough that no user has.
first_free_id() {
  cat /etc/subuid /etc/subgid 2>/dev/null | awk -F: 'NF == 3 { print $2, $3 }' | sort -n |
    awk -v needed="$needed_ids" '
      BEGIN { first = 100000 }
      first + needed <= $1 { exit }
      $1 + $2 > first { first = $1 + $2 }
      END { print first }'
}

# Whether the user has containers, volumes or images. The files in them belong
# to the IDs that the user has now.
has_containers() {
  home=$(getent passwd "$user" | cut -d: -f6)
  # Asking Podman creates files, so it only happens if the user ran Podman before.
  [ -e "$home/.local/share/containers" ] || [ -e "$home/.config/containers" ] || return 1
  # If Podman cannot tell, there may be some.
  listed=$(as_user 'podman ps --all --quiet && podman volume ls --quiet && podman images --all --quiet') || return 0
  [ -n "$listed" ]
}

# What is missing. Each change has a line that says what it does.

missing_packages=
for package in $packages; do
  is_installed "$package" || missing_packages="$missing_packages $package"
done
update_podman=no install_clock=no add_user=no set_clock=no add_uids=no add_gids=no open_ports=no linger=no delegate=no start=no start_bus=no keep_journal=no plan=

change() { plan="$plan  - $1
"; }

if [ "$(clock_says NTPSynchronized)" != yes ]; then
  if [ "$(clock_says CanNTP)" != yes ]; then
    install_clock=yes
    missing_packages="$missing_packages $clock_package"
  elif [ "$(clock_says NTP)" != yes ]; then
    set_clock=yes
    change 'Turn on the synchronization of the clock'
  fi
fi
if is_installed podman && is_too_old "$(podman --version | awk '{ print $3 }')"; then
  update_podman=yes
  change 'Update Podman, which is too old for Nori'
fi
if [ -n "$missing_packages" ] || [ "$update_podman" = yes ]; then
  [ "$family" != arch ] || change 'Update the whole system, because Arch Linux supports no other way to install a package'
fi
[ -z "$missing_packages" ] || change "Install$missing_packages, and what they need"
user_exists || {
  add_user=yes
  change "Create the user $user, without a password"
}
[ "$(count_ids /etc/subuid)" -ge "$needed_ids" ] || add_uids=yes
[ "$(count_ids /etc/subgid)" -ge "$needed_ids" ] || add_gids=yes
if [ "$add_uids" = yes ] || [ "$add_gids" = yes ]; then
  if user_exists && has_containers; then
    stop "$user has containers, volumes or images, or Podman cannot tell, and a range of $(count_ids /etc/subuid) user IDs and $(count_ids /etc/subgid) group IDs instead of $needed_ids of each.
Their files belong to IDs of that range, so changing it can break them. Remove
them and run this again, or keep them and run the command that this gives, which
adds IDs and leaves the range as it is: sudo -iu $user nori doctor"
  fi
  case $add_uids$add_gids in
    yesyes) kinds='user and group' ;;
    yesno) kinds=user ;;
    *) kinds=group ;;
  esac
  first=$(first_free_id)
  range=$first-$((first + needed_ids - 1))
  change "Give $user the $kinds IDs $range, for its containers"
fi
if [ "$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)" -gt "$first_port" ]; then
  open_ports=yes
  change "Let every user listen on ports from $first_port, in $port_setting"
fi
[ -e "/var/lib/systemd/linger/$user" ] || {
  linger=yes
  change "Let services of $user run while nobody is logged in"
}
# Until the user exists, root tells what the system gives to every user.
id=$(id -u "$user" 2>/dev/null) || id=0
runtime=/run/user/$id
controllers=" $(systemctl show "user@$id.service" --property=DelegateControllers --value) "
for controller in cpu memory pids; do
  case $controllers in *" $controller "*) ;; *) delegate=yes ;; esac
done
if [ "$delegate" = yes ]; then
  change "Let every user limit the CPU, memory and processes of what they run, in $delegate_setting"
  [ "$add_user" = yes ] || change "For that, restart the services of $user, which stops its containers"
elif [ "$add_user" = no ] && ! systemctl --quiet is-active "user@$id.service"; then
  [ "$linger" = yes ] || {
    start=yes
    change "Start the services of $user"
  }
elif [ "$add_user" = no ] && [ ! -e "$runtime/bus" ]; then
  start_bus=yes
  change "Start the message bus of $user, which Podman needs to limit what apps use"
fi
users_read_journal || {
  keep_journal=yes
  change "Keep the journal of the system on the disk, where $user can read the logs of its apps, in $journal_setting"
}

if [ -z "$plan" ]; then
  echo 'This machine is already prepared. Nothing was changed.'
  exit 0
fi

# A machine that has just started may still be setting its clock.
if { [ -n "$missing_packages" ] || [ "$update_podman" = yes ]; } &&
  [ "$(clock_says NTPSynchronized)" != yes ] && [ "$(clock_says NTP)" = yes ]; then
  echo 'Waiting for the clock to synchronize'
  wait_for_clock
fi

# Arch Linux is not asked, because it only offers the newest version.
if [ "$family" != arch ] && { [ "$update_podman" = yes ] || ! is_installed podman; }; then
  echo 'Asking this system which version of Podman it offers'
  offered=$(offered_podman) || offered=
  [ -n "$offered" ] || stop 'this system does not say which version of Podman it offers.
Solve what it says above and run this again. If its clock is wrong, set it first, as in: sudo date --set "2026-12-31 23:59"'
  ! is_too_old "$offered" || stop "this system offers Podman $offered, and Nori needs $needed_podman or later"
fi

printf 'This will change the machine:\n\n%s\n' "$plan"
if [ "$confirmed" = no ]; then
  [ -t 0 ] || stop 'run it in a terminal to be asked, or with --yes'
  printf 'Continue? [y/N] '
  read -r reply || reply=
  case $reply in
    y | Y | yes) ;;
    *) stop 'you did not confirm' ;;
  esac
fi

# From here on, the machine changes.

trap 'echo "The machine is not completely prepared. Solve the problem above and run this again." >&2' EXIT

# Installs the packages that are missing, or updates Podman, or both.
# shellcheck disable=SC2086 # each word of missing_packages is a package
install_packages() {
  [ "$update_podman" = no ] || missing_packages="$missing_packages podman"
  case $family in
    debian)
      export DEBIAN_FRONTEND=noninteractive
      attempts=0
      until apt-get --quiet update; do # it fails while the daily updates of the system run
        attempts=$((attempts + 1))
        [ "$attempts" -lt 12 ]
        sleep 5
      done
      apt-get --option DPkg::Lock::Timeout=300 --quiet --yes install $missing_packages
      ;;
    fedora)
      dnf --assumeyes install $missing_packages
      [ "$update_podman" = no ] || dnf --assumeyes upgrade podman # installing it again does not update it
      ;;
    suse)
      export ZYPP_LOCK_TIMEOUT=300
      zypper --non-interactive refresh
      # It installed them too if it exits with 102 or 103, which ask for a restart.
      zypper --non-interactive install $missing_packages || case $? in 102 | 103) ;; *) return 1 ;; esac
      ;;
    arch) pacman -Syu --needed --noconfirm $missing_packages ;;
  esac
}

if [ "$set_clock" = yes ]; then
  timedatectl set-ntp true
  echo 'Waiting for the clock to synchronize'
  wait_for_clock
fi
if [ -n "$missing_packages" ] || [ "$update_podman" = yes ]; then
  install_packages
fi
if [ "$install_clock" = yes ]; then
  systemctl enable --now "$clock_service"
fi
if [ "$add_user" = yes ]; then
  # Without a range of IDs, which would be too small.
  useradd --create-home --shell /bin/bash --key SUB_UID_COUNT=0 --key SUB_GID_COUNT=0 "$user"
fi
if [ "$add_uids" = yes ] || [ "$add_gids" = yes ]; then
  touch /etc/subuid /etc/subgid
  [ "$add_uids" = no ] || usermod --add-subuids "$range" "$user"
  [ "$add_gids" = no ] || usermod --add-subgids "$range" "$user"
  [ "$add_user" = yes ] || as_user 'podman system migrate' # it may run already, with the IDs from before
fi
if [ "$open_ports" = yes ]; then
  mkdir -p "$(dirname "$port_setting")"
  echo "net.ipv4.ip_unprivileged_port_start=$first_port" >"$port_setting"
  sysctl --quiet --load "$port_setting"
fi
if [ "$linger" = yes ]; then
  loginctl enable-linger "$user"
fi
if [ "$delegate" = yes ]; then
  mkdir -p "$(dirname "$delegate_setting")"
  printf '[Service]\nDelegate=cpu memory pids\n' >"$delegate_setting"
  systemctl daemon-reload
  # Podman 5.7 stops working if its containers end with the services, so it stops
  # them itself first.
  [ "$add_user" = yes ] || as_user 'podman system migrate'
  systemctl restart "user@$(id -u "$user").service"
fi
if [ "$linger" = yes ] || [ "$start" = yes ]; then
  systemctl start "user@$(id -u "$user").service" # and wait until it runs
fi
if [ "$start_bus" = yes ]; then
  as_user "export XDG_RUNTIME_DIR=$runtime && systemctl --user daemon-reload && systemctl --user start dbus.socket"
fi
if [ "$keep_journal" = yes ]; then
  mkdir -p "$(dirname "$journal_setting")"
  printf '[Journal]\nStorage=persistent\nSplitMode=uid\n' >"$journal_setting"
  systemctl restart systemd-journald
  journalctl --flush
fi
wait_for_clock

trap - EXIT
printf '\nThis machine is prepared. Check it with: sudo -iu %s nori doctor\n' "$user"
