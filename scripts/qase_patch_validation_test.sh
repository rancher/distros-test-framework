#!/usr/bin/env bash
# Exercise the workflow writer with a local Qase fixture. No network or credentials are used.
set -eu
script=$(cd "$(dirname "$0")" && pwd)/qase-patch-validation.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export QASE_FIXTURE="$tmp/runs" QASE_RUN_IDS_FILE="$tmp/ids.json"
export QASE_API_TOKEN=fixture REQUEST_ID=first PATCH_CYCLE='December 2026'
export RCS='v1.35.12-rc1,v1.36.4-rc1'

cat > "$tmp/curl" <<'CURL'
#!/usr/bin/env bash
set -eu
case " $* " in
    *" --get "*)
        if [[ ${FAIL_SEARCH:-} == yes ]]; then exit 22; fi
        for arg do
            case "$arg" in search=*) title=${arg#search=} ;; esac
        done
        jq -cs --arg title "$title" '{status:true,result:{entities:map(select(.title|contains($title)))}}' "$QASE_FIXTURE"
        ;;
    *"/milestone/"*)
        printf '%s\n' '{"status":true,"result":{"entities":[{"id":1,"title":"December 2026 Patch Validation"}]}}' 200
        ;;
    *" --request POST "*)
        while [[ $1 != --data ]]; do shift; done
        id=$((100 + $(wc -l < "$QASE_FIXTURE")))
        jq -c --argjson id "$id" '. + {id:$id,status:0}' <<<"$2" >> "$QASE_FIXTURE"
        printf '{"status":true,"result":{"id":%d}}\n' "$id"
        ;;
    *) echo 'unexpected curl arguments' >&2; exit 1 ;;
esac
CURL
chmod +x "$tmp/curl"
export PATH="$tmp:$PATH"

k3s='K3S December 2026 Patch Validation for v1.35.12+k3s1'
printf '{"title":"%s","id":10,"status":1}\n{"title":"%s","id":11,"status":2}\n{"title":"%s (copy)","id":12,"status":0}\n' \
    "$k3s" "$k3s" "$k3s" > "$QASE_FIXTURE"
bash "$script"
jq -e --arg k "$k3s" 'length == 4 and .[$k] > 100' "$QASE_RUN_IDS_FILE" >/dev/null
cp "$QASE_RUN_IDS_FILE" "$tmp/original"
jq -se '[.[] | select(.plan_id==14)]|length==2' "$QASE_FIXTURE" >/dev/null
jq -se '[.[] | select(.plan_id==20)]|length==2' "$QASE_FIXTURE" >/dev/null

# The next queued dispatch uses a different request ID and RC, and must return the first four IDs.
REQUEST_ID=second RCS='v1.35.12-rc2+k3s1,v1.36.4-rc2+rke2r1,v1.35.12-rc2' bash "$script"
cmp "$tmp/original" "$QASE_RUN_IDS_FILE"
[[ $(wc -l < "$QASE_FIXTURE") -eq 7 ]]

jq -c --arg k "$k3s" 'select(.title != $k)' "$QASE_FIXTURE" > "$tmp/partial"
cp "$tmp/partial" "$QASE_FIXTURE"
if bash "$script"; then echo 'accepted a partial set' >&2; exit 1; fi
cmp "$tmp/partial" "$QASE_FIXTURE"
if FAIL_SEARCH=yes bash "$script"; then echo 'accepted a failed search' >&2; exit 1; fi
cmp "$tmp/partial" "$QASE_FIXTURE"
echo 'Qase workflow creation, reuse, partial set and search failure passed.'
