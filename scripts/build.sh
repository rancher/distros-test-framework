#!/bin/bash

set -x
set -eu

DEBUG="${DEBUG:-false}"

TRIM_JOB_NAME=$(basename "$JOB_NAME")

# Only the rancherday1 suite needs Chromium; other jobs keep the smaller image.
CHROMIUM=false
if [ "${TEST_DIRECTORY:-}" = "rancherday1" ]; then CHROMIUM=true; fi

if [ "false" != "${DEBUG}" ]; then
    env | sort | sed -E 's/(.*SECRET.*|.*TOKEN.*|.*PASSWORD.*|.*KEY_ID.*|.*ACCESS_KEY.*|.*PEM.*)=.*/\1=<REDACTED>/'
fi

count=0
while [[ 3 -gt $count ]]; do
    docker build . -f scripts/Dockerfile.jenkins --build-arg CHROMIUM="$CHROMIUM" \
        -t acceptance-tests-"${TRIM_JOB_NAME}""${BUILD_NUMBER}"

    BUILD_EXIT_CODE=$?
    if [[ $BUILD_EXIT_CODE -eq 0 ]]; then break; fi
    count=$((count + 1))
    echo "Repeating failed Docker build ${count} of 3..."
done

