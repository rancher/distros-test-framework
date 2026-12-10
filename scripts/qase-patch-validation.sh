#!/usr/bin/env bash

# Qase Patch Validation Run Creation Script.

PS4='+(${LINENO}): '
set -eo pipefail
trap 'echo "Error on line $LINENO: $BASH_COMMAND"' ERR

validate_token() {
    if [[ -z "$QASE_API_TOKEN" ]]; then
        echo "Error: Missing required var QASE_API_TOKEN."
        exit 1
    fi
}

set_vars() {
    QASE_PROJECT_CODE='K3SRKE2'
    QASE_TAG='team-rke2'
    PATCH_CYCLE=${PATCH_CYCLE:-$(LC_ALL=C date -u '+%B %Y')}
    local months='January|February|March|April|May|June|July|August|September|October|November|December'
    if [[ ! $PATCH_CYCLE =~ ^($months)\ [0-9]{4}$ ]]; then
        echo "Invalid patch cycle" >&2
        exit 1
    fi
    QASE_MILESTONE="$PATCH_CYCLE Patch Validation"
    IFS=',' read -r -a rcs <<<"$RCS"

    # Optional id from the release bot, appended to each run description so the bot can find
    # the runs this dispatch created. Restricted charset: it is spliced into the JSON body.
    if [[ -n "$REQUEST_ID" && ! "$REQUEST_ID" =~ ^[A-Za-z0-9._-]{1,64}$ ]]; then
        echo "Error: invalid REQUEST_ID '$REQUEST_ID'."
        exit 1
    fi
}

# Function to find the milestone with the exact given name. Sets MILESTONE_ID, empty if none exists.
find_milestone() {
    local search
    search=$(jq -rn --arg t "$QASE_MILESTONE" '$t|@uri')

    # A failed search must stop the script: treating it as "no milestone" would create a duplicate.
    local http_code
    RESPONSE=$(curl -sS --request GET -w '\n%{http_code}' \
        --url "https://api.qase.io/v1/milestone/$QASE_PROJECT_CODE?search=$search&limit=100" \
        --header "Token: $QASE_API_TOKEN" --header 'accept: application/json')
    http_code="${RESPONSE##*$'\n'}"
    RESPONSE="${RESPONSE%$'\n'*}"
    if [[ "$http_code" != "200" ]] || ! echo "$RESPONSE" | jq -e '.status == true and (.result.entities | type == "array")' >/dev/null 2>&1; then
        echo "Error: milestone search failed (HTTP $http_code): $RESPONSE"
        exit 1
    fi

    # lowest id wins, so reruns in the same month keep using the first milestone.
    MILESTONE_ID=$(echo "$RESPONSE" | jq --arg t "$QASE_MILESTONE" \
        '[.result.entities[] | select(.title == $t) | .id] | min // empty')
}

# Function to reuse the milestone with given name, or create it. It will return milestone ID.
create_milestone() {
    if [[ -z "$QASE_MILESTONE" ]]; then
        echo "Error: Missing required QASE_MILESTONE."
        exit 1
    fi

    find_milestone
    if [[ -n "$MILESTONE_ID" ]]; then
        echo "Reusing existing milestone ID: $MILESTONE_ID"
        return
    fi

    RESPONSE=$(curl -s --request POST \
        --url "https://api.qase.io/v1/milestone/$QASE_PROJECT_CODE" \
        --header "Token: $QASE_API_TOKEN" --header 'Content-Type: application/json' \
        --data '{
                "title": "'"$QASE_MILESTONE"'"
            }' )

    # extract milestone ID from response.
    MILESTONE_ID=$(echo "$RESPONSE" | jq '.result.id')
    if [[ -z "$MILESTONE_ID" || "$MILESTONE_ID" == "null" ]]; then
        echo "Failed to create milestone."
        exit 1
    fi

    echo "$MILESTONE_ID"
}

# Print the newest active exact match. A failed search must never trigger a create.
active_run_id() {
    local title=$1 page count candidate best=0 offset=0
    while :; do
        page=$(curl -fsS --get "https://api.qase.io/v1/run/$QASE_PROJECT_CODE" \
            --header "Token: $QASE_API_TOKEN" --data-urlencode "search=$title" \
            --data "limit=100" --data "offset=$offset") || return 1
        count=$(jq -er 'select(.status == true) | .result.entities | arrays | length' <<<"$page") || return 1
        candidate=$(jq -er --arg title "$title" \
            '[.result.entities[] | select(.title == $title and .status == 0) | .id] | max // 0' <<<"$page") || return 1
        if (( candidate > best )); then
            best=$candidate
        fi
        if (( count < 100 )); then
            break
        fi
        offset=$((offset + count))
    done
    echo "$best"
}

process() {
    local product rc version suffix plan title id i existing=0
    local -a titles=() plans=() candidates=() ids=()
    local run_ids='{}' seen_versions
    local version_pattern='^v[0-9]+\.[0-9]+\.[0-9]+(-rc[0-9]+)?(\+(k3s[0-9]+|rke2r[0-9]+))?$'
    for product in RKE2 K3S; do
        seen_versions=' '
        case "$product" in
            RKE2) suffix=rke2r1; plan=14 ;;
            K3S)  suffix=k3s1; plan=20 ;;
        esac
        for rc in "${rcs[@]}"; do
            if [[ ! $rc =~ $version_pattern ]]; then
                echo "Invalid patch version: $rc" >&2
                return 1
            fi
            version=${rc%%+*}
            version=${version%-rc*}
            title="$product $QASE_MILESTONE for $version+$suffix"
            if [[ $seen_versions == *" $version "* ]]; then
                continue
            fi
            seen_versions+="$version "
            id=$(active_run_id "$title")
            titles+=("$title")
            plans+=("$plan")
            candidates+=("$rc")
            ids+=("$id")
            if (( id > 0 )); then
                existing=$((existing + 1))
            fi
        done
    done

    if (( existing > 0 && existing < ${#titles[@]} )); then
        echo "Only $existing of ${#titles[@]} titles have active Qase runs. No runs were created." >&2
        return 1
    fi
    if (( ${#titles[@]} == 0 )); then
        echo "No RCs supplied" >&2
        return 1
    fi
    if (( existing == 0 )); then
        create_milestone
    fi

    for i in "${!titles[@]}"; do
        TITLE=${titles[i]}
        RUN_ID=${ids[i]}
        if (( RUN_ID == 0 )); then
            QASE_TEST_PLAN_ID=${plans[i]}
            DESCRIPTION="Version: ${candidates[i]}"
            if [[ -n $REQUEST_ID ]]; then
                DESCRIPTION+=" | Release bot request: $REQUEST_ID"
            fi
            create_test_run
        fi
        echo "Qase run $RUN_ID: $TITLE"
        run_ids=$(jq -c --arg t "$TITLE" --argjson id "$RUN_ID" '.[$t]=$id' <<<"$run_ids")
    done
    if [[ -n ${QASE_RUN_IDS_FILE:-} ]]; then
        printf '%s\n' "$run_ids" > "$QASE_RUN_IDS_FILE"
    fi
}

# Function to create test run with given parameters being: title, description, milestone id, plan id and tag.
create_test_run() {
    TAG_JSON='["'"$QASE_TAG"'"]'

    RESPONSE=$(curl -s --request POST \
        --url "https://api.qase.io/v1/run/$QASE_PROJECT_CODE" \
        --header "Token: $QASE_API_TOKEN" --header 'Content-Type: application/json' \
        --data '{
                "title": "'"$TITLE"'",
                "description": "'"$DESCRIPTION"'",
                "milestone_id": '"$MILESTONE_ID"',
                "tags": '"$TAG_JSON"',
                "include_all_cases": false,
                "plan_id": '"$QASE_TEST_PLAN_ID"'
            }' )
    echo "response status is: $(echo "$RESPONSE" | jq -r '.status // .error // "unknown"')"

    echo "Created Qase Test Run with:"
    echo "Title: $TITLE"
    echo "Description: $DESCRIPTION"
    echo "Milestone:  $MILESTONE_ID"

    # extract run ID from response, fail if not found since its crutial step.
    RUN_ID=$(echo "$RESPONSE" | jq '.result.id')
    if [[ -z "$RUN_ID" || "$RUN_ID" == "null" ]]; then
        echo "Failed to create test run."
        exit 1
    fi

    echo "Created test run with ID: $RUN_ID"
}

main() {
    validate_token
    set_vars
    process
}

main "$@"
