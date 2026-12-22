#!/bin/sh
# Prepares a machine to run Nori without root. This is the only part of Nori
# that needs root, and it runs once:
#
#   sudo sh prepare-machine.sh
#
# It shows what it will change and asks before it changes anything. With --yes,
# it does not ask. Running it again changes only what is missing.
set -eu

user=nori
needed_ids=16777216 # enough for 256 projects
first_port=80
port_setting=/etc/sysctl.d/90-nori.conf
delegate_setting=/etc/systemd/system/user@.service.d/90-nori.conf
packages='podman uidmap passt dbus-user-session'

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

system=$(. /etc/os-release && echo "${ID:-} ${VERSION_ID:-}") || system=unknown
case $system in
  'debian 13' | 'ubuntu 26.04') ;;
  *) stop "this script prepares Debian 13 and Ubuntu 26.04, and this system is $system" ;;
esac

[ "$(id -u)" = 0 ] || stop 'preparing a machine needs root. Run: sudo sh prepare-machine.sh'

# What the machine has.

is_installed() { [ "$(dpkg-query --show --showformat='${db:Status-Status}' "$1" 2>/dev/null)" = installed ]; }
user_exists() { getent passwd "$user" >/dev/null; }
as_user() { runuser --login "$user" --command "$1"; }
clock_says() { timedatectl show --property="$1" --value; }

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
add_user=no set_clock=no add_ids=no open_ports=no linger=no delegate=no start=no start_bus=no plan=

change() { plan="$plan  - $1
"; }

if [ "$(clock_says NTPSynchronized)" != yes ]; then
  if [ "$(clock_says CanNTP)" != yes ]; then
    missing_packages="$missing_packages systemd-timesyncd"
  elif [ "$(clock_says NTP)" != yes ]; then
    set_clock=yes
    change 'Turn on the synchronization of the clock'
  fi
fi
[ -z "$missing_packages" ] || change "Install$missing_packages, and what they need"
user_exists || {
  add_user=yes
  change "Create the user $user, without a password"
}
if [ "$(count_ids /etc/subuid)" -lt "$needed_ids" ] || [ "$(count_ids /etc/subgid)" -lt "$needed_ids" ]; then
  if user_exists && has_containers; then
    stop "$user has containers, volumes or images, or Podman cannot tell, and a range of $(count_ids /etc/subuid) user IDs and $(count_ids /etc/subgid) group IDs instead of $needed_ids of each.
Their files belong to IDs of that range, so changing it can break them. Remove
them and run this again, or keep them and run the command that this gives, which
adds IDs and leaves the range as it is: sudo -iu $user nori doctor"
  fi
  add_ids=yes
  first=$(first_free_id)
  range=$first-$((first + needed_ids - 1))
  change "Give $user the user and group IDs $range, for its containers"
fi
if [ "$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)" -gt "$first_port" ]; then
  open_ports=yes
  change "Let every user listen on ports from $first_port, in $port_setting"
fi
[ -e "/var/lib/systemd/linger/$user" ] || {
  linger=yes
  change "Let services of $user run while nobody is logged in"
}
if user_exists; then
  service=user@$(id -u "$user").service
  runtime=/run/user/$(id -u "$user")
  controllers=" $(systemctl show "$service" --property=DelegateControllers --value) "
  for controller in cpu memory pids; do
    case $controllers in *" $controller "*) ;; *) delegate=yes ;; esac
  done
  if [ "$delegate" = yes ]; then
    change "Let $user limit the CPU, memory and processes of apps, in $delegate_setting, and restart its services"
  elif ! systemctl --quiet is-active "$service"; then
    [ "$linger" = yes ] || {
      start=yes
      change "Start the services of $user"
    }
  elif [ ! -e "$runtime/bus" ]; then
    start_bus=yes
    change "Start the message bus of $user, which Podman needs to limit what apps use"
  fi
fi

if [ -z "$plan" ]; then
  echo 'This machine is already prepared. Nothing was changed.'
  exit 0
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

# With a wrong clock, the system refuses the packages as not valid yet.
wait_for_clock() {
  attempts=0
  while [ "$(clock_says NTPSynchronized)" != yes ]; do
    attempts=$((attempts + 1))
    if [ "$attempts" -gt 120 ]; then
      echo 'The clock is still not synchronized. If it is wrong, packages and certificates look invalid.' >&2
      return
    fi
    sleep 1
  done
}

if [ "$set_clock" = yes ]; then
  timedatectl set-ntp true
fi
if [ -n "$missing_packages" ]; then
  if [ "$(clock_says CanNTP)" = yes ]; then
    echo 'Waiting for the clock to synchronize'
    wait_for_clock
  fi
  export DEBIAN_FRONTEND=noninteractive
  attempts=0
  until apt-get --quiet update; do # it fails while the daily updates of the system run
    attempts=$((attempts + 1))
    [ "$attempts" -lt 12 ]
    sleep 5
  done
  # shellcheck disable=SC2086 # each word is a package
  apt-get --option DPkg::Lock::Timeout=300 --quiet --yes install $missing_packages
fi
if [ "$add_user" = yes ]; then
  # Without a range of IDs, which would be too small.
  useradd --create-home --shell /bin/bash --key SUB_UID_COUNT=0 --key SUB_GID_COUNT=0 "$user"
fi
if [ "$add_ids" = yes ]; then
  touch /etc/subuid /etc/subgid
  usermod --add-subuids "$range" --add-subgids "$range" "$user"
  [ "$add_user" = yes ] || as_user 'podman system migrate' # it may run already, with the IDs from before
fi
if [ "$open_ports" = yes ]; then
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
  systemctl restart "$service"
fi
if [ "$linger" = yes ] || [ "$start" = yes ]; then
  systemctl start "user@$(id -u "$user").service" # and wait until it runs
fi
if [ "$start_bus" = yes ]; then
  as_user "export XDG_RUNTIME_DIR=$runtime && systemctl --user daemon-reload && systemctl --user start dbus.socket"
fi
wait_for_clock

trap - EXIT
printf '\nThis machine is prepared. Check it with: sudo -iu %s nori doctor\n' "$user"
