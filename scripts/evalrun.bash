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
# (bash defers traps while a foreground child runs) and is forwarded to
# the whole group: the step and whatever it started (notmuch, the
# compiler), which are waited for before exit; SIGKILL after ten seconds.
set -m
child=
run() {
	"$@" &
	child=$!
	wait "$child"
	child=
}
forward() {
	if [[ -n $child ]]; then
		kill -TERM -- "-$child" 2>/dev/null || true
		# The step gets ten seconds to go; then the group is killed.
		{ sleep 10; kill -KILL -- "-$child" 2>/dev/null; } &
		local dog=$!
		wait "$child" 2>/dev/null || true
		kill -- "-$dog" 2>/dev/null || true
		# Whatever else was in the group (reparented once the step went).
		for _ in $(seq 50); do
			kill -0 -- "-$child" 2>/dev/null || break
			sleep 0.1
		done
		kill -KILL -- "-$child" 2>/dev/null || true
	fi
	exit 130
}
trap forward INT TERM HUP
