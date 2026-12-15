#!/bin/sh
# Run the captain checks with local API fixtures: sh scripts/release_checks_test.sh
set -u

script="$(cd "$(dirname "$0")" && pwd)/release_checks.sh"
root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
pass=0
fail=0

# curl stub: refs from $root/refs.json; 60 assets for the tag in $root/good-tag, else 3.
# $root/fail-refs or $root/fail-release makes that call fail like curl -f on an HTTP error.
mkdir -p "$root/bin"
cat > "$root/bin/curl" <<EOF
#!/bin/sh
for url; do :; done
echo "\$url" >> "$root/curl.log"
fail() { echo "curl: (22) The requested URL returned error: \$1" >&2; exit 22; }
case "\$url" in
  */rancher/rke2/compare/*) [ -e "$root/fail-compare" ] && fail 404 ;;
  */git/matching-refs/tags/*) [ -e "$root/fail-refs" ] && fail 403 ;;
  */releases/tags/*) [ -e "$root/fail-release" ] && fail 502 ;;
esac
case "\$url" in
  */compare/*) cat "$root/compare.json" ;;
  */system-agent-installer-k3s/tags*)
    echo '{"results":[{"name":"v1.37.4-rc3-k3s1"},{"name":"v1.37.4-rc3-k3s1-linux-amd64"},{"name":"v1.37.4-rc3-k3s1-linux-arm64"}]}' ;;
  */k3s-upgrade/tags*) echo '{"results":[{"name":"v1.37.4-rc3-k3s1"}]}' ;;
  */k3s-io/k3s/releases) echo '[{"tag_name":"v1.37.4-rc3+k3s1"}]' ;;
  */k3s-io/k3s/releases/tags/*) jq -n '{assets:[range(16)]}' ;;
  */git/matching-refs/tags/*) cat "$root/refs.json" ;;
  */releases/tags/\$(sed 's/+/%2B/g' "$root/good-tag")) echo '{"assets":[$(awk 'BEGIN { for (i = 1; i <= 60; i++) printf "%s%d", (i > 1 ? "," : ""), i }')]}' ;;
  *) echo '{"assets":[1,2,3]}' ;;
esac
EOF
cat > "$root/bin/skopeo" <<'EOF'
#!/bin/sh
echo '{"Tags":["v1.37.4-rc3-k3s1"]}'
EOF
chmod +x "$root/bin/curl" "$root/bin/skopeo"
# every check below runs against the stub
PATH="$root/bin:$PATH"

# refs <tag>...: the matching-refs answer for these tags, in the given order
refs() {
  printf '[' > "$root/refs.json"
  sep=""
  for t; do printf '%s{"ref":"refs/tags/%s"}' "$sep" "$t" >> "$root/refs.json"; sep=","; done
  printf ']\n' >> "$root/refs.json"
}

# lookup <version>: runs the packaging check and prints its output
lookup() {
  (
    version="$1"
    cd "$root" || exit 1
    set +u -- -v "$version"
    # shellcheck disable=SC2034 # both are read by the sourced script
    RELEASE_CHECKS_FUNCTIONS_ONLY=1 VERSION="$version"
    # shellcheck source=/dev/null
    . "$script"
    verify_asset_count_rke2_packaging
  ) 2>&1
}

# check <name> <condition-exit-code> <output>
check() {
  if [ "$2" = 0 ]; then echo "PASS: $1"; pass=$((pass + 1)); else echo "FAIL: $1"; echo "$3"; fail=$((fail + 1)); fi
}

v="v1.37.1-rc2+rke2r1"

refs "$v.testing.2" "$v.testing.10" "$v.testing.1"
echo "$v.testing.10" > "$root/good-tag"
out="$(lookup "$v")"
case "$out" in *"PASS: RKE2 packaging assets ($v.testing.10)"*) true ;; *) false ;; esac
check "highest .testing.N wins numerically, whatever the order" $? "$out"

refs "$v.testing.0"
echo "$v.testing.0" > "$root/good-tag"
out="$(lookup "$v")"
case "$out" in *"PASS: RKE2 packaging assets ($v.testing.0)"*) true ;; *) false ;; esac
check "a single rebuild-less tag is found" $? "$out"

refs "$v.testing.3-extra" "$v.testingx"
out="$(lookup "$v")"
case "$out" in *"packaging release tag not found"*) true ;; *) false ;; esac
check "tags without a numeric .testing.N suffix are ignored" $? "$out"

refs
out="$(lookup "$v")"
case "$out" in *"packaging release tag not found"*) true ;; *) false ;; esac
check "an empty list means the tag does not exist" $? "$out"

touch "$root/fail-refs"
out="$(lookup "$v")"
rm "$root/fail-refs"
case "$out" in *"GitHub API lookup failed for the packaging tags"*) true ;; *) false ;; esac
check "an HTTP error on the tag lookup is a failed lookup, not a missing tag" $? "$out"

for body in '{"message":"Git Repository is empty."}' '<html>502 Bad Gateway</html>'; do
  printf '%s\n' "$body" > "$root/refs.json"
  out="$(lookup "$v")"
  case "$out" in *"GitHub API lookup failed for the packaging tags"*) true ;; *) false ;; esac
  check "a non-list answer ($body) is a failed lookup" $? "$out"
done

refs "$v.testing.1"
touch "$root/fail-release"
out="$(lookup "$v")"
rm "$root/fail-release"
case "$out" in *"GitHub API lookup failed for release $v.testing.1"*) true ;; *) false ;; esac
check "an HTTP error on the release lookup is a failed lookup, not 0 assets" $? "$out"

# A longer version sharing the prefix (rke2r10 for rke2r1) is never taken for this one.
refs "$v.testing.2" "${v}0.testing.9"
echo "$v.testing.2" > "$root/good-tag"
out="$(lookup "$v")"
case "$out" in *"PASS: RKE2 packaging assets ($v.testing.2)"*) true ;; *) false ;; esac
check "a tag of a longer version with the same prefix is ignored" $? "$out"

# A version that is not a release tag never reaches a URL: no curl call, and the run fails.
: > "$root/curl.log"
out=$(cd "$root" && sh "$script" -v 'v1.37.1+rke2r1/../x' 2>&1)
rc=$?
[ "$rc" = 1 ] && printf '%s' "$out" | grep -q "not a release tag" && [ ! -s "$root/curl.log" ]
check "a version that is not a release tag is refused before any request" $? "$out"

run_checks() {
  : > "$root/curl.log"
  out=$(PRIME_RC_REGISTRY=docker://registry.example.invalid/test \
    LTS_ARTIFACT_BASE_URL=https://artifacts.example.invalid sh "$script" "$@" 2>&1)
  rc=$?
}

# GitHub compares the RC (base) to the release branch (head).
comparison() {
  jq -n --arg status "$1" --argjson behind "$2" --arg merge "$3" \
    '{status:$status, behind_by:$behind, base_commit:{sha:("a"*40)}, merge_base_commit:{sha:($merge*40)}}' \
    > "$root/compare.json"
}

k3s=v1.37.4-rc3+k3s1
rke2=v1.37.4-rc3+rke2r1
for status in identical ahead; do
  comparison "$status" 0 a
  run_checks -v "$k3s"
  [ "$rc" = 0 ] && grep -Fq '/k3s-io/k3s/compare/v1.37.4-rc3%2Bk3s1...release-1.37?' "$root/curl.log"
  check "K3s RC passes when the release branch is $status" $? "$out"
done

for status in diverged behind; do
  comparison "$status" 1 b
  run_checks -v "$rke2,$k3s"
  [ "$rc" = 1 ] && printf '%s' "$out" | grep -Fq "FAIL: $rke2" &&
    grep -Fq '/rancher/rke2/compare/v1.37.4-rc3%2Brke2r1...release-1.37?' "$root/curl.log" &&
    grep -Fq '/k3s-io/k3s/compare/' "$root/curl.log" && [ "$(wc -l < "$root/curl.log")" -eq 2 ]
  check "reject $status RCs before artifact checks and continue to the next tag" $? "$out"
done

comparison ahead 0 b
run_checks -v "$k3s"
[ "$rc" = 1 ] && printf '%s' "$out" | grep -Fq 'release-1.37'
check "an inconsistent merge base cannot pass" $? "$out"

for body in '{}' '{"status":"ahead"}' '<html>502</html>'; do
  printf '%s\n' "$body" > "$root/compare.json"
  run_checks -v "$k3s"
  [ "$rc" = 1 ] && printf '%s' "$out" | grep -Fq 'release-1.37'
  check "fail closed on an invalid branch response ($body)" $? "$out"
done

comparison identical 0 a
touch "$root/fail-compare"
run_checks -v "$rke2,$k3s"
[ "$rc" = 1 ] && printf '%s' "$out" | grep -Fq "FAIL: $rke2: cannot verify" &&
  printf '%s' "$out" | grep -Fq "PASS: $k3s: RC commit is on k3s-io/k3s/release-1.37"
check "a successful K3s check cannot hide an earlier RKE2 lookup failure" $? "$out"

run_checks -l v1.32.13-rc1+rke2r3
[ "$rc" = 1 ] && grep -Fq '/rancher/rke2/compare/v1.32.13-rc1%2Brke2r3...release-1.32?' "$root/curl.log" &&
  [ "$(wc -l < "$root/curl.log")" -eq 1 ] && printf '%s' "$out" | grep -Fq 'release-1.32'
check "fail before LTS downloads if GitHub cannot resolve the branch or tag" $? "$out"

run_checks -v v1.37.3+k3s1
grep -Fq '/k3s-io/k3s/releases' "$root/curl.log" && ! grep -q '/compare/' "$root/curl.log"
check "GA artifacts do not require a release branch lookup" $? "$out"

echo "PASS=$pass FAIL=$fail"
[ "$fail" = 0 ]
