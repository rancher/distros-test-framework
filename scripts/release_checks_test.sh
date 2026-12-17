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
# RPM hosts serve the repository built by rpm_repo; a URL containing the text in $root/rpm-404 is missing.
# $root/rpm-head replaces the "<status> <content-length>" that a HEAD request for an RPM prints.
mkdir -p "$root/bin"
cat > "$root/bin/curl" <<EOF
#!/bin/sh
for url; do :; done
echo "\$url" >> "$root/curl.log"
fail() { echo "curl: (22) The requested URL returned error: \$1" >&2; exit 22; }
case "\$url" in
  https://rpm*)
    for arg; do [ "\$prev" = --output ] && out=\$arg; prev=\$arg; done
    status=200
    [ -e "$root/rpm-404" ] && case "\$url" in *"\$(cat "$root/rpm-404")"*) status=404 ;; esac
    case "\$url" in
      */repomd.xml) [ "\$status" = 200 ] && cp "$root/repomd.xml" "\$out"; printf '%s' "\$status"; exit 0 ;;
    esac
    [ "\$status" = 404 ] && fail 404
    case "\$url" in
      */primary.xml.gz) cp "$root/primary.xml.gz" "\$out" ;;
      */public.key) : > "\$out" ;;
      *) if [ -e "$root/rpm-head" ]; then cat "$root/rpm-head"; else printf '200 1000'; fi ;;
    esac
    exit 0 ;;
esac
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
  */system-agent-installer-rke2/tags*)
    echo '{"results":[{"name":"v1.37.4-rke2r1"},{"name":"v1.37.4-rke2r1-windows-1809-amd64"},{"name":"v1.37.4-rke2r1-windows-ltsc2022-amd64"},{"name":"v1.37.4-rke2r1-linux-amd64"},{"name":"v1.37.4-rke2r1-linux-arm64"}]}' ;;
  */rke2-upgrade/tags*) echo '{"results":[{"name":"v1.37.4-rke2r1"}]}' ;;
  */rancher/rke2/releases) echo '[{"tag_name":"v1.37.4+rke2r1"}]' ;;
  */rancher/rke2/releases/tags/*) jq -n '{assets:[range(74)]}' ;;
  */rke2-packaging/tags*) echo '[{"name":"v1.37.4+rke2r1.testing.0"}]' ;;
  */k3s-io/k3s/releases) echo '[{"tag_name":"v1.37.4-rc3+k3s1"}]' ;;
  */k3s-io/k3s/releases/tags/*) jq -n '{assets:[range(16)]}' ;;
  */git/matching-refs/tags/*) cat "$root/refs.json" ;;
  */releases/tags/\$(sed 's/+/%2B/g' "$root/good-tag")) echo '{"assets":[$(awk 'BEGIN { for (i = 1; i <= 60; i++) printf "%s%d", (i > 1 ? "," : ""), i }')]}' ;;
  *) echo '{"assets":[1,2,3]}' ;;
esac
EOF
cat > "$root/bin/skopeo" <<'EOF'
#!/bin/sh
echo '{"Tags":["v1.37.4-rc3-k3s1","v1.37.4-rke2r1"]}'
EOF
# Signatures are always good, unless $root/bad-signature exists.
cat > "$root/bin/gpg" <<'EOF'
#!/bin/sh
EOF
cat > "$root/bin/gpgv" <<EOF
#!/bin/sh
[ ! -e "$root/bad-signature" ] || { echo "gpgv: BAD signature" >&2; exit 1; }
EOF
chmod +x "$root/bin/curl" "$root/bin/skopeo" "$root/bin/gpg" "$root/bin/gpgv"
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

# rpm_repo <version> <package>...: a repository with these packages for both architectures
rpm_repo() {
  version="$1"; shift
  {
    echo '<metadata xmlns="http://linux.duke.edu/metadata/common">'
    for name; do
      for arch in x86_64 aarch64; do
        echo "<package><name>$name</name><arch>$arch</arch><version ver=\"$version\"/><location href=\"$name-$version.$arch.rpm\"/><size package=\"1000\"/></package>"
      done
    done
    echo '</metadata>'
  } | gzip -c > "$root/primary.xml.gz"
  sum=$(sha256sum "$root/primary.xml.gz" 2>/dev/null || shasum -a 256 "$root/primary.xml.gz")
  cat > "$root/repomd.xml" <<EOF
<repomd><data type="primary"><checksum type="sha256">${sum%% *}</checksum>
<location href="repodata/primary.xml.gz"/><size>$(($(wc -c < "$root/primary.xml.gz")))</size></data></repomd>
EOF
}

# rpm_lookup <version> [channels]: runs the RPM check; sets out, passed and failed
rpm_lookup() {
  : > "$root/curl.log"
  out=$(
    exec 2>&1
    version="$1" channels="${2:-}"
    cd "$root" || exit 1
    set +u -- -v "$version"
    # shellcheck disable=SC2034 # read by the sourced script
    RELEASE_CHECKS_FUNCTIONS_ONLY=1 VERSION="$version" RPM_CHANNELS="$channels"
    # shellcheck source=/dev/null
    . "$script"
    verify_rpm_repositories
  )
  passed=$(printf '%s\n' "$out" | grep -c '^PASS: ')
  failed=$(printf '%s\n' "$out" | grep -c '^FAIL: ')
}

ga=v1.37.4+rke2r1
all="rke2-common rke2-server rke2-agent"
# shellcheck disable=SC2086 # one argument per package
rpm_repo 1.37.4~rke2r1 $all
rpm_lookup "$ga"
[ "$passed/$failed" = 20/0 ] && ! grep -Fv 'https://rpm-testing.rancher.io/' "$root/curl.log" &&
  [ "$(grep -c '/rke2/testing/1.37/.*/prime/repodata/repomd.xml$' "$root/curl.log")" = 10 ]
check "a GA checks community and Prime testing RPMs on every target by default" $? "$out"

rpm_lookup "$ga" latest,stable
[ "$passed/$failed" = 40/0 ] && ! grep -q 'rpm-testing' "$root/curl.log" &&
  grep -q 'https://rpm.rancher.io/rke2/latest/1.37/' "$root/curl.log" &&
  grep -q 'https://rpm.rancher.io/rke2/stable/1.37/' "$root/curl.log"
check "RPM_CHANNELS selects latest and stable" $? "$out"

echo /prime/ > "$root/rpm-404"
rpm_lookup "$ga"
[ "$passed/$failed" = 10/10 ] && [ "$(printf '%s\n' "$out" | grep -c '^FAIL: .*/prime/: .*HTTP 404')" = 10 ]
check "missing Prime repositories fail while community still passes" $? "$out"

echo rke2-agent-1.37.4~rke2r1.aarch64.rpm > "$root/rpm-404"
rpm_lookup "$ga"
[ "$passed/$failed" = 10/10 ] && printf '%s' "$out" | grep -q 'listed but not downloadable'
check "an RPM listed in the metadata but absent from the server fails" $? "$out"
rm "$root/rpm-404"

for head in '204 ' '302 ' '200 10'; do
  printf '%s' "$head" > "$root/rpm-head"
  rpm_lookup "$ga"
  [ "$passed/$failed" = 0/20 ]
  check "an RPM answered with '$head' (status, length) fails" $? "$out"
done
printf '200 ' > "$root/rpm-head"
rpm_lookup "$ga"
[ "$passed/$failed" = 20/0 ]
check "an RPM without Content-Length passes on HTTP 200" $? "$out"
rm "$root/rpm-head"

touch "$root/bad-signature"
rpm_lookup "$ga"
[ "$passed/$failed" = 0/20 ] && printf '%s' "$out" | grep -q 'BAD signature'
check "an invalid repository signature fails" $? "$out"
rm "$root/bad-signature"

rpm_repo 1.37.4~rke2r1 rke2-common rke2-server
rpm_lookup "$ga"
[ "$passed/$failed" = 0/20 ] && printf '%s' "$out" | grep -q 'rke2-agent 1.37.4~rke2r1 (x86_64) is not in'
check "a repository without one of the three packages fails" $? "$out"

# Only the RPMs differ between these two runs, so they alone decide the exit status.
refs "$ga.testing.0"
echo "$ga.testing.0" > "$root/good-tag"
run_checks -v "$ga"
[ "$rc" = 1 ] && [ "$(printf '%s\n' "$out" | sed '/FAILURE SUMMARY/,$d' | grep '^FAIL: ' | grep -vc 'testing RPMs')" = 0 ]
check "a full RKE2 run fails when only an RPM is missing" $? "$out"

# shellcheck disable=SC2086 # one argument per package
rpm_repo 1.37.4~rke2r1 $all
run_checks -v "$ga"
[ "$rc" = 0 ] && [ "$(printf '%s\n' "$out" | grep -c '^PASS: testing RPMs')" = 20 ]
check "a full RKE2 run includes the RPM repositories" $? "$out"

# shellcheck disable=SC2086 # one argument per package
rpm_repo 1.37.4~rc4~rke2r1 $all
rpm_lookup "$ga"
[ "$passed/$failed" = 0/20 ]
check "RC packages do not satisfy the GA version" $? "$out"

rpm_lookup v1.37.4-rc4+rke2r1 stable
[ "$passed/$failed" = 20/0 ] && ! grep -Fv 'https://rpm-testing.rancher.io/' "$root/curl.log"
check "an RC always uses the testing channel" $? "$out"

for channels in stabel "," "testing," "testing
stabel"; do
  rpm_lookup "$ga" "$channels"
  [ "$passed/$failed" = 0/1 ] && [ ! -s "$root/curl.log" ]
  check "RPM_CHANNELS=$channels is refused before any request" $? "$out"
done

echo "PASS=$pass FAIL=$fail"
[ "$fail" = 0 ]
