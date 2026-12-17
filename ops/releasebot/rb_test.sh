#!/bin/sh
# Each rb verb runs the pinned binary through credentials.py run with the runbook's flags (stubs record
# them); a wrong word prints the usage; a failed pin leaves nothing behind and touches nothing else.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/pin"
# shellcheck disable=SC2016 # the stub expands them when it runs
printf '#!/bin/sh\necho "$GITHUB_TOKEN $*" >>"%s/args"\n' "$tmp" >"$tmp/pin/releasebot"
chmod +x "$tmp/pin/releasebot"
cat >"$tmp/credentials.py" <<EOF
import os, sys
if sys.argv[1] == "dtf-ref":
    open("$tmp/args", "a").write("dtf-ref " + sys.argv[2] + "\\n")
    sys.exit(0)
assert sys.argv[1:3] == ["run", "--"], sys.argv
os.environ["GITHUB_TOKEN"] = "tok"
os.execvp(sys.argv[3], sys.argv[3:])
EOF

rb() {
	RELEASEBOT_PIN=$tmp/pin RELEASEBOT_CREDENTIALS=$tmp/credentials.py RELEASEBOT_ENV_FILE=$tmp/env "$here/rb" "$@"
}

check() {
	want=$1
	shift
	: >"$tmp/args"
	rb "$@" >/dev/null
	got=$(cat "$tmp/args")
	if [ "$got" != "$want" ]; then
		echo "rb $*: ran '$got', want '$want'" >&2
		exit 1
	fi
}

P=$tmp/pin
triage="-triage-local -triage-manifest $P/triage-skill.sha256"
bumps="-matrix $P/matrix.yaml -bumps-config $P/bumps.yaml"
check "tok -message v1.37.3-rc1+k3s1 v1.37.3-rc1+rke2r1 -matrix $P/matrix.yaml" dry-run v1.37.3-rc1+k3s1 v1.37.3-rc1+rke2r1
check "tok -message v1.37.3-rc1+k3s1 baler -dry-run=false -matrix $P/matrix.yaml $triage" run v1.37.3-rc1+k3s1 baler
tag=v1.35.12-rc3+k3s1
check "tok -message $tag baler -matrix $P/matrix.yaml -skip-phase 1,k3s:5 -skip-job a,b,c" \
	dry-run --skip-phase 1 "$tag" --skip-job=a,b baler --skip-phase=k3s:5 --skip-job c
check "tok -message $tag -dry-run=false -matrix $P/matrix.yaml $triage -skip-phase 5" run "$tag" --skip-phase 5
check "tok -resume -dry-run=false -matrix $P/matrix.yaml $triage" resume
check "tok -bumps $bumps -bumps-product rke2" bumps-dry-run rke2
check "tok -bumps -dry-run=false -poll 30s $bumps $triage" bumps
check "tok -bumps -dry-run=false -poll 30s $bumps -bumps-product rke2 -bumps-accept 11744,11746 $triage" bumps accept=11744,11746 rke2
check "tok -bumps -resume -dry-run=false -poll 30s $bumps $triage" resume-bumps
check "tok -bumps-post k3s.md -bumps-close" post k3s.md close
check "tok -commit-issues -message v1.37.3-rc1+k3s1 v1.37.3-rc1+rke2r1" commits v1.37.3-rc1+k3s1 v1.37.3-rc1+rke2r1
check "tok -commit-issues -message " commits
check "tok -commit-issues -message nov" commits nov
check "dtf-ref " dtf-ref ""

for bad in "run" "run $tag --skip-phase" "run $tag --skip-job=" "dry-run $tag --skip-pahse 5" "resume --skip-phase 5" \
	"bumps k8s" "bumps accept=" "bumps accept=1,x" "bumps accept=1," "post" "post k3s.md now" "dtf-ref" "nothing"; do
	# shellcheck disable=SC2086 # each case is its words
	if rb $bad >/dev/null 2>&1; then
		echo "rb $bad: no usage error" >&2
		exit 1
	fi
done

# A commit that does not build: no pinned folder, no worktree left, and an old path left alone.
repo=$tmp/dtf
git init -q "$repo"
mkdir -p "$repo/config/releasebot" "$repo/ops/releasebot" "$tmp/home/releasebot"
touch "$repo/config/releasebot/matrix.yaml" "$repo/config/releasebot/bumps.yaml" "$repo/ops/releasebot/triage-skill.sha256"
git -C "$repo" add -A
git -C "$repo" -c user.name=t -c user.email=t@t commit -qm t
sha=$(git -C "$repo" rev-parse HEAD)
mkdir -p "$tmp/releasebot-$sha"
echo keep >"$tmp/releasebot-$sha/uncommitted"
if HOME=$tmp/home TMPDIR=$tmp RELEASEBOT_DTF_DIR=$repo "$here/rb" pin "$sha" >/dev/null 2>&1; then
	echo "rb pin: a commit without cmd/releasebot was pinned" >&2
	exit 1
fi
if [ "$(git -C "$repo" worktree list | wc -l)" -ne 1 ] || [ -n "$(ls -A "$tmp/home/releasebot")" ] ||
	[ "$(cat "$tmp/releasebot-$sha/uncommitted")" != keep ] || ls -d "$tmp"/releasebot-pin.* >/dev/null 2>&1; then
	echo "rb pin: a failed pin left something behind or touched another path" >&2
	exit 1
fi

# rb pin switches only after the new pin's triage evals pass (stubbed), retries a failed one in a new run
# directory, compares with the current pin, evaluates a pin once, and pins without evals on RB_SKIP_EVAL=1
# or a pin from before them.
pinned() {
	d=$tmp/home2/releasebot/$(printf %.7s "$1")
	mkdir -p "$d"
	printf '#!/bin/sh\nexit 0\n' >"$d/releasebot"
	touch "$d/matrix.yaml" "$d/triage-skill.sha256"
	chmod +x "$d/releasebot"
	if [ "$2" = eval ]; then
		# shellcheck disable=SC2016 # the stub expands them when it runs
		# like releasebot-eval: a run directory whose records.jsonl exists is refused
		printf '#!/bin/sh\necho "$*" >>"%s/eval-args"\nfor a; do if [ "$prev" = -out ]; then [ ! -e "$a/records.jsonl" ] || exit 9; mkdir -p "$a"; touch "$a/records.jsonl"; [ -n "${NO_REPORT:-}" ] || echo {} >"$a/report.json"; fi; prev=$a; done\nexit "${EVAL_RC:-0}"\n' \
			"$tmp" >"$d/releasebot-eval"
		chmod +x "$d/releasebot-eval"
	fi
	echo "$d"
}
pin2() {
	HOME=$tmp/home2 TMPDIR=$tmp RELEASEBOT_DTF_DIR=$repo RELEASEBOT_CREDENTIALS=$tmp/credentials.py \
		RELEASEBOT_ENV_FILE=$tmp/env "$here/rb" pin "$@" >/dev/null 2>&1
}
current() { readlink "$tmp/home2/releasebot/current" 2>/dev/null || true; }
# A subshell: sh keeps an assignment made before a function call (VAR=x fn) after it returns.
git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m second
sha2=$(git -C "$repo" rev-parse HEAD)
git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m third
sha3=$(git -C "$repo" rev-parse HEAD)
d1=$(pinned "$sha" eval)
d2=$(pinned "$sha2" eval)
d3=$(pinned "$sha3" none)

# a run that passes but whose report cannot be kept as the next baseline does not pin either
if (NO_REPORT=1 pin2 "$sha") || [ -n "$(current)" ] || [ -f "$d1/eval/passed" ]; then
	echo "rb pin: pinned although the passing run's report could not be kept" >&2
	exit 1
fi
if (EVAL_RC=1 pin2 "$sha") || [ -n "$(current)" ]; then
	echo "rb pin: switched to a pin whose triage evals failed" >&2
	exit 1
fi
if ! pin2 "$sha" || [ "$(current)" != "$d1" ] || [ ! -f "$d1/eval/passed" ] ||
	! grep -q -- "run -fixtures -trials 3 -judge -triage-manifest $d1/triage-skill.sha256 -out $d1/eval/run\." "$tmp/eval-args" ||
	[ ! -f "$d1/eval/report.json" ]; then
	echo "rb pin: a passing pin was not switched to, or ran other evals: $(cat "$tmp/eval-args")" >&2
	exit 1
fi
runs=$(wc -l <"$tmp/eval-args")
if ! pin2 "$sha" || [ "$(wc -l <"$tmp/eval-args")" -ne "$runs" ]; then
	echo "rb pin: a pin that passed was evaluated again" >&2
	exit 1
fi
if ! pin2 "$sha2" || [ "$(current)" != "$d2" ] || ! tail -1 "$tmp/eval-args" | grep -q -- "-baseline $d1/eval/report.json"; then
	echo "rb pin: the new pin was not compared with the current one: $(tail -1 "$tmp/eval-args")" >&2
	exit 1
fi
rm -rf "$d2/eval"
if ! (EVAL_RC=1 RB_SKIP_EVAL=1 pin2 "$sha2") || [ "$(current)" != "$d2" ] || ! pin2 "$sha3" || [ "$(current)" != "$d3" ]; then
	echo "rb pin: RB_SKIP_EVAL=1 or a pin from before the evals did not pin" >&2
	exit 1
fi

# A branch left in the env file (rb dtf-ref) is told before bumps too.
echo "RELEASEBOT_DTF_REF=releasebot-qainfra-rc1" >"$tmp/env"
if ! rb bumps-dry-run rke2 2>&1 >/dev/null | grep -q "sets RELEASEBOT_DTF_REF"; then
	echo "rb bumps-dry-run: no warning for the env file's RELEASEBOT_DTF_REF" >&2
	exit 1
fi

echo "rb_test: ok"
