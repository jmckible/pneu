# The wrapper shared by scripts/ctaeval and scripts/trackeval, sourced with
# name set to the script's: it parses <account> [N=300], picks the config
# (${NAME}_CONFIG, uppercased, or ~/.config/pneu/config.json), makes the
# private temp dir ($TMPDIR/<name>.XXXXXX, 0700) and removes it on exit,
# and defines run, which each step goes through (docs/actions.md,
# "Evaluating it").

usage() { sed -n '5p' "$0" | sed 's/^# *//' >&2; exit 2; }
(($# >= 1 && $# <= 2)) || usage
account=$1 n=${2:-300}
[[ $n =~ ^[1-9][0-9]*$ ]] || usage
config_var=${name^^}_CONFIG
config=${!config_var:-${XDG_CONFIG_HOME:-$HOME/.config}/pneu/config.json}

dir=$(mktemp -d "${TMPDIR:-/tmp}/$name.XXXXXX") # 0700
# Chromium's helpers may outlive the browser by a moment, still writing to
# the profile: retry until the directory is gone.
cleanup() {
	for _ in $(seq 50); do
		rm -rf "$dir" 2>/dev/null
		[[ -e $dir ]] || return 0
		sleep 0.1
	done
	echo "$name: could not remove $dir" >&2
}
trap cleanup EXIT

# run starts a step as a background job in its own process group (job
# control, set -m) and waits for it, so a signal reaches the trap at once
# (bash defers traps while a foreground child runs). The trap has the whole
# group told to end, the step and whatever it started (notmuch, the
# compiler), and waits for it before exit; SIGKILL after ten seconds.
#
# The group is signalled only from inside, as group 0, by the shell that
# leads it (lead). This script can't do it by the group's number: bash reaps
# a job the moment it ends, and from then on the number may be another's.
# So it asks, by a line on a FIFO, which nobody reads once the leader has
# gone.
set -m
mkfifo "$dir/ask"
exec {ask}<>"$dir/ask"
child=
run() {
	lead "$@" &
	child=$!
	wait "$child"
	child=
}
lead() {
	local step asked ended= status=0 stat
	# Group 0 is signalled below, so this shell must lead a group of its
	# own: without one (no job control) that would be the caller's.
	stat=$(<"/proc/$BASHPID/stat") && read -r -a stat <<<"${stat##*) }"
	if [[ ${stat[2]-} != "$BASHPID" ]]; then
		echo "$name: a step has no process group of its own" >&2
		exit 70
	fi
	trap : TERM # lives through its own, below; the step has the default
	"$@" <&0 {ask}>&- &
	step=$!
	read -r _ <&"$ask" &
	asked=$!
	wait -n -p ended "$step" "$asked" || status=$?
	if [[ $ended == "$step" ]]; then
		echo >&"$ask" # the read's end
		wait "$asked"
		exit "$status"
	fi
	kill -TERM 0
	for _ in $(seq 100); do
		[[ $(exec pgrep -g 0) != "$BASHPID" ]] || exit 143
		sleep 0.1
	done
	kill -KILL 0
}
forward() {
	if [[ -n $child ]]; then
		echo >&"$ask"
		wait "$child" 2>/dev/null || true
	fi
	exit 130
}
trap forward INT TERM HUP
