#!/bin/sh
# Makes this machine a server of a company's: installs Crewlet as that company's own server gave it, asks to join with the code that the
# dashboard showed, and has systemd run it. What it writes is one directory, ~/crewlet, and one unit of systemd's.
#
# As root, for a cloud provider's start-up script, that is /var/lib/crewlet, with the programs in /opt/crewlet, and all of it is the user
# crewlet's, who runs Crewlet: nothing of Crewlet's ever runs as root. Run again, it goes on where it was.
set -eu

#: what the server that gave it fills in

say() { printf '%s\n' "$*"; }
die() {
	printf '%s\n' "$*" >&2
	exit 1
}

# sum is what the file $1 holds, and nothing where there is none.
sum() { if [ -f "$1" ]; then sha256sum "$1" | cut -d ' ' -f 1; fi; }

# word is $1 as one word of a unit's: in quotes, with what systemd reads in there kept as it is. command_word is it for the one line where a dollar
# names a variable.
word() { printf '"%s"' "$(printf '%s' "$1" | sed 's/[\\"]/\\&/g; s/%/%%/g')"; }
command_word() { word "$1" | sed 's/\$/$$/g'; }

# around is the PATH of the shell that this was run in, which finds what an agent works with, and the proxy that this machine gets out by.
around() {
	printf 'Environment=%s\n' "$(word "PATH=$home/.local/bin:$PATH")"
	env | grep -i '^\(https\{0,1\}\|no\|all\)_proxy=' | while IFS= read -r set; do printf 'Environment=%s\n' "$(word "$set")"; done
}

# program gets the program $1, whose sum is $2. Another release of the company's servers has no such one, so it is asked for again: the next
# may reach a server that has it.
program() {
	if [ "$(sum "$bin/$1")" = "$2" ]; then return; fi
	tries=1
	until mine curl -fsS --compressed -o "$bin/$1.new" "$address/fleet/join/${code%%-*}/programs/$2"; do
		if [ "$tries" -ge 10 ]; then die "$address didn't give this machine the program $1. Get another line under Settings › Nodes, and run that."; fi
		tries=$((tries + 1))
		sleep 3
	done
	if [ "$(sum "$bin/$1.new")" != "$2" ]; then die "What came for the program $1 isn't what the company's server runs, so something between this machine and $address changes it."; fi
	mine chmod 755 "$bin/$1.new"
	# ASKED BEFORE IT TAKES THE PLACE of the one that runs here, since this server would be left with none that starts.
	if [ "$1" = crewlet ] && [ -e "$dir/crewlet.yaml" ] && ! said=$(mine "$bin/crewlet.new" run "$dir/crewlet.yaml" -check 2>&1); then
		die "$said
The release that the company runs by now doesn't start with this server's settings, so this server goes on with the one that it has."
	fi
	mine mv -f "$bin/$1.new" "$bin/$1"
	changed=yes
}

# unit is what systemd is told. KillMode: a stop is for Crewlet alone, which has its agents finish, where systemd would end their programs too.
# TimeoutStopSec: a turn of five minutes, and the 150 s that Crewlet needs beside it. OOMPolicy: a run that took too much memory is ended by
# itself. Nothing in here narrows what it may do, since containers of its user's need that, and Crewlet walls in what it runs by itself.
unit() {
	cat <<UNIT
$ours
[Unit]
Description=Crewlet
StartLimitIntervalSec=0
$1

[Service]
$2
$(around)
ExecStart=$(command_word "$bin/crewlet") run $(command_word "$dir/crewlet.yaml")
Restart=on-failure
RestartSec=5
KillMode=mixed
TimeoutStopSec=450
OOMPolicy=continue

[Install]
WantedBy=$3
UNIT
}

# ours is the first line of a unit that this wrote.
ours="# Written by Crewlet's script as this server joined: https://docs.crewlet.com/engine/latest/guides/adding-a-server/"

main() {
	code=${1-}
	case $code in
	*[!0-9a-z-]* | -* | *-) code= ;;
	*-*) ;;
	*) code= ;;
	esac
	if [ -z "$code" ]; then die "The code is missing. Run the whole line, as it stands under Settings › Nodes."; fi
	if [ "$(uname -s)" != Linux ] || [ "$(uname -m)" != "$machine" ]; then
		die "The company's server gives programs for Linux on $machine, and this machine is $(uname -s) on $(uname -m). Install Crewlet here yourself, then run: crewlet join $address $code"
	fi
	if [ -n "$loader" ] && [ ! -e "$loader" ]; then die "Crewlet needs a Linux with glibc, such as Debian, Ubuntu or Fedora. This one is without $loader."; fi
	for tool in curl sha256sum; do
		if ! command -v "$tool" >/dev/null; then die "Install $tool on this machine, and run the line again."; fi
	done

	if [ "$(id -u)" -eq 0 ]; then
		# APART FROM THE DATA, since SELinux lets systemd start no program that lies under /var. ROOT MAKES THESE TWO ALONE, which lie in
		# directories of its own: for one further down the user crewlet may have put a link by now, to have root give it what that names.
		dir=/var/lib/crewlet bin=/opt/crewlet/bin
		if ! id crewlet >/dev/null 2>&1; then
			useradd --comment Crewlet --home-dir "$dir" --no-create-home --user-group --shell /bin/sh crewlet
		fi
		install -d -o crewlet -g crewlet -m 750 "$dir"
		install -d -o crewlet -g crewlet -m 755 "${bin%/*}"
		home=$(getent passwd crewlet | cut -d : -f 6)
		mine() { runuser -u crewlet -- env HOME="$home" "$@"; }
		ctl() { systemctl "$@"; }
		at=/etc/systemd/system/crewlet.service log="journalctl -u crewlet"
	else
		home=$HOME dir=$HOME/crewlet bin=$HOME/crewlet/bin
		mkdir -p "$dir"
		mine() { "$@"; }
		ctl() { systemctl --user "$@"; }
		at=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/crewlet.service log="journalctl --user -u crewlet"
	fi
	cd "$dir"
	# WHAT IS ANOTHER NODE'S STAYS AS IT IS: a machine that has Crewlet already may be one of the company's own servers.
	if [ -e "$dir/crewlet.yaml" ] && ! grep -qxF "$given" "$dir/crewlet.yaml"; then
		die "This machine has Crewlet already, with settings of its own in $dir/crewlet.yaml. The line is for one that has none."
	fi
	if [ -e "$at" ] && ! grep -qxF "$ours" "$at"; then
		die "This machine has Crewlet already: $at isn't from here. The line is for one that has none."
	fi

	changed=no
	mine mkdir -p "$bin"
	# The label by which SELinux knows a directory of programs. What comes in there gets it too.
	if [ "$(id -u)" -eq 0 ] && command -v restorecon >/dev/null; then restorecon "$bin"; fi
	while read -r name is; do
		program "$name" "$is" </dev/null
	done <<PROGRAMS
$programs
PROGRAMS
	if [ ! -e "$dir/crewlet.yaml" ]; then
		mine "$bin/crewlet" join "$address" "$code" -dir "$dir" -installed
	fi

	start="$bin/crewlet run $dir/crewlet.yaml"
	if [ ! -d /run/systemd/system ]; then die "Nothing here starts a program with the machine, since it runs without systemd. Start Crewlet with: $start"; fi
	stays=yes
	if [ "$(id -u)" -eq 0 ]; then
		told=$(unit "Wants=network-online.target
After=network-online.target" "User=crewlet" multi-user.target)
	else
		user=$(id -un)
		loginctl enable-linger "$user" 2>/dev/null || [ -e "/var/lib/systemd/linger/$user" ] || stays=no
		XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
		export XDG_RUNTIME_DIR
		tries=1
		until ctl show-environment >/dev/null 2>&1; do
			if [ "$tries" -ge 10 ]; then die "systemd runs nothing for $user on this machine. Start Crewlet with: $start"; fi
			tries=$((tries + 1))
			sleep 1
		done
		mkdir -p "${at%/*}"
		told=$(unit "" "" default.target)
	fi
	if [ ! -e "$at" ] || [ "$told" != "$(cat "$at")" ]; then
		say "$told" >"$at"
		changed=yes
	fi
	ctl daemon-reload
	ctl enable --quiet crewlet.service
	if [ "$changed" = yes ]; then ctl restart crewlet.service; else ctl start crewlet.service; fi

	tries=1
	until [ -e "$dir/node.db.started" ]; do
		if [ "$tries" -ge 60 ]; then die "Crewlet has been started, and isn't up yet. See why with: $log"; fi
		tries=$((tries + 1))
		sleep 1
	done
	if [ "$stays" = no ]; then
		die "Crewlet runs, and stops once you sign out, since this machine keeps no program of $user's running. Somebody who administers it changes that with: loginctl enable-linger $user"
	fi
	say "Crewlet runs on this machine now, and starts with it. What it does: $log"
}

# CALLED LAST, so that a script which came in part does nothing.
main "$@"
