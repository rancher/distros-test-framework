#!/bin/sh

while getopts v:l:p:dh OPTION
do 
    case "${OPTION}"
        in
        v) 
            INPUT=${OPTARG}
            LTS="false"
        ;;
        l) 
            INPUT=${OPTARG}
            LTS="true"
        ;;
        p) PAGE_SIZE=${OPTARG};;
        d) DEBUG="true"
           echo "DEBUG mode is ON"
           ;;
        h|?)
            echo "
        Usage: 
            
            $(basename "$0") [-v <version_comma_separated> ] [-l <version_comma_separated> ] [-p <page_size_integer_value> ] [-d]

            -d: debug. If flag is used, debug mode is ON and prints the curl commands executed.
            -v: version to test. Ex: v1.31.6-rc1+rke2r1,v1.31.6-rc1+k3s1,v1.31.5+rke2r1
            -l: Prime-only/LTS RKE2 version to test (index, registry and RPMs). Ex: v1.32.13-rc1+rke2r3
            LTS_RPM_TARGETS: comma-separated RPM targets; default slemicro/x86_64.
            LTS_ARTIFACT_BASE_URL: private HTTPS artifact root; required for -l.
            PRIME_RC_REGISTRY: private docker:// registry/namespace; required for RCs.
            RPM_CHANNELS: comma-separated RKE2 RPM channels checked with -v (testing,latest,stable);
                default testing. RCs always use testing.
            -p: page size for curl commands to fetch data from docker hub or github. Default is 200.
            -h: help - usage is displayed
            "
            exit 1
            ;;
        esac
done

# Set defaults if not provided
if [ -z "${INPUT}" ]; then
    echo "Provide public versions with -v or Prime-only/LTS RKE2 versions with -l."
    exit 1
fi
if [ -z "${DEBUG}" ]; then
    DEBUG="false"
fi
if [ -z "${PAGE_SIZE}" ]; then
    PAGE_SIZE=200
fi

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/release-checks.XXXXXX") || exit 1
trap 'rm -rf "$WORK_DIR"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$WORK_DIR" || exit 1
FAILURE_FILE="failure_results"
export LTS_ARTIFACT_BASE_URL PRIME_RC_REGISTRY

redact_output () {
    awk '
        function replace_literal(text, value, replacement, pos, result) {
            if (value == "") return text
            while ((pos = index(text, value)) != 0) {
                result = result substr(text, 1, pos - 1) replacement
                text = substr(text, pos + length(value))
            }
            return result text
        }
        BEGIN {
            urls[1] = ENVIRON["LTS_ARTIFACT_BASE_URL"]
            urls[2] = ENVIRON["PRIME_RC_REGISTRY"]
            labels[1] = "<REDACTED_PRIME_ARTIFACT_URL>"
            labels[2] = "<REDACTED_REGISTRY>"
            for (i = 1; i <= 2; i++) {
                sub(/\/+$/, "", urls[i])
                hosts[i] = urls[i]
                sub(/^[a-z]+:\/\//, "", hosts[i])
                sub(/[:\/].*$/, "", hosts[i])
            }
        }
        {
            line = $0
            for (i = 1; i <= 2; i++) line = replace_literal(line, urls[i], labels[i])
            for (i = 1; i <= 2; i++) line = replace_literal(line, hosts[i], labels[i])
            print line
            fflush()
        }
    '
}

require_endpoint () {
    if [ "$(printf '%s' "$2" | tr -d '\r\n')" != "$2" ] ||
        ! printf '%s\n' "$2" | LC_ALL=C grep -Eq "^$3://[a-zA-Z0-9][a-zA-Z0-9.:-]*(/[a-zA-Z0-9._~+/-]*)?$"; then
        echo "FAIL: configure $1 as a $3:// endpoint without credentials, query or fragment." >&2
        return 1
    fi
}

debug_log () {
    if [ "${DEBUG}" = true ]; then
        echo "$ $1"
    fi
}

verify_count () {
    # $1 count $2 expected_count $3 log item we are checking
    COUNT="$1"
    EXPECTED_COUNT="$2"
    DESCRIPTION="$3"

    if [ "${COUNT}" -eq "${EXPECTED_COUNT}" ] || [ "${COUNT}" -gt "${EXPECTED_COUNT}" ]; then
        echo "PASS: ${DESCRIPTION} Count is ${COUNT}."
    else
        echo "FAIL: ${VERSION}: Not found enough ${DESCRIPTION}. Expected count ${EXPECTED_COUNT} but got ${COUNT}." | tee -a "${FAILURE_FILE}"
    fi
}

verify_system_agent_installers () {
    SAI_OUTPUT_FILE="sys_agent_installers"
    SYSTEM_AGENT_INSTALLER_URL="https://registry.hub.docker.com/v2/repositories/rancher/system-agent-installer-${PRODUCT}/tags?page_size=${PAGE_SIZE}"
    
    printf '\n==== VERIFY SYSTEM AGENT INSTALLER FOR Product: %s Version Prefix: %s Version Suffix: %s: ====\n' "${PRODUCT}" "${VERSION_PREFIX}" "${VERSION_SUFFIX}"

    if echo "${VERSION_PREFIX}" | grep -q "rc"; then
        debug_log "curl -L -s \"${SYSTEM_AGENT_INSTALLER_URL}\" | jq -r \".results[].name\" | grep ${VERSION_PREFIX} | grep ${VERSION_SUFFIX} | tee -a \"${SAI_OUTPUT_FILE}\""
        curl -L -s "${SYSTEM_AGENT_INSTALLER_URL}" | jq -r ".results[].name" | grep "${VERSION_PREFIX}" | grep "${VERSION_SUFFIX}" | tee -a "${SAI_OUTPUT_FILE}"
    else
        debug_log "curl -L -s \"${SYSTEM_AGENT_INSTALLER_URL}\" | jq -r \".results[].name\" | grep ${VERSION_PREFIX} | grep ${VERSION_SUFFIX} | grep -v \"rc\" | tee -a \"${SAI_OUTPUT_FILE}\""
        curl -L -s "${SYSTEM_AGENT_INSTALLER_URL}" | jq -r ".results[].name" | grep "${VERSION_PREFIX}" | grep "${VERSION_SUFFIX}" | grep -v "rc" | tee -a "${SAI_OUTPUT_FILE}"
    fi

    SAI_COUNT=$(wc -l < "${SAI_OUTPUT_FILE}")
    WINDOWS_COUNT=$(grep -c "windows" "${SAI_OUTPUT_FILE}")
    LINUX_ARM_COUNT=$(grep -c "linux-arm64" "${SAI_OUTPUT_FILE}")
    LINUX_AMD_COUNT=$(grep -c "linux-amd64" "${SAI_OUTPUT_FILE}")
    
    if [ "${PRODUCT}" = "rke2" ]; then
        verify_count "${SAI_COUNT}" "5" "Total images"
        verify_count "${WINDOWS_COUNT}" "2" "Windows images"
    else
        verify_count "${SAI_COUNT}" "3" "Total images"
    fi

    verify_count "${LINUX_ARM_COUNT}" "1" "Linux arm images"
    verify_count "${LINUX_AMD_COUNT}" "1" "linux-amd64 images"

    rm -rf "${SAI_OUTPUT_FILE}"
}

verify_upgrade_images () {
    UPG_OUTPUT_FILE="upgrade_images"
    UPGRADE_IMAGES_URL="https://registry.hub.docker.com/v2/repositories/rancher/${PRODUCT}-upgrade/tags?page_size=${PAGE_SIZE}"
    
    printf '\n==== VERIFY UPGRADE IMAGES FOR Product: %s Version Prefix: %s Version Suffix: %s: ====\n' "${PRODUCT}" "${VERSION_PREFIX}" "${VERSION_SUFFIX}"
    
    if echo "${VERSION_PREFIX}" | grep -q "rc"; then
        debug_log "curl -L -s ${UPGRADE_IMAGES_URL} | jq -r \".results[].name\" | grep ${VERSION_PREFIX} | grep ${VERSION_SUFFIX}"
        curl -L -s "${UPGRADE_IMAGES_URL}" | jq -r ".results[].name" | grep "${VERSION_PREFIX}" | grep "${VERSION_SUFFIX}" | tee -a "${UPG_OUTPUT_FILE}"
    else
        debug_log "curl -L -s ${UPGRADE_IMAGES_URL} | jq -r \".results[].name\" | grep ${VERSION_PREFIX} | grep ${VERSION_SUFFIX} | grep -v \"rc\""
        curl -L -s "${UPGRADE_IMAGES_URL}" | jq -r ".results[].name" | grep "${VERSION_PREFIX}" | grep "${VERSION_SUFFIX}" | grep -v "rc" | tee -a "${UPG_OUTPUT_FILE}"
    fi
    
    UPGRADE_COUNT=$(wc -l < "${UPG_OUTPUT_FILE}")
    verify_count "${UPGRADE_COUNT}" "1" "Upgrade images"
    
    rm -rf "${UPG_OUTPUT_FILE}"
}

verify_rc_branch () (
    case "$PRODUCT" in
        rke2) repo=rancher/rke2 ;;
        k3s) repo=k3s-io/k3s ;;
    esac

    version=${VERSION#v}
    branch="release-${version%.*}"
    tag=$(printf '%s' "$VERSION" | sed 's/+/%2B/g')
    url="https://api.github.com/repos/$repo/compare/$tag...$branch?per_page=1"
    debug_log "GET $url"

    # The tag is the base. The release branch can advance after the RC is cut.
    if ! curl --disable -fsS --connect-timeout 10 --max-time 30 --retry 2 --retry-max-time 60 \
        -H 'Accept: application/vnd.github+json' "$url" > branch.json ||
        ! jq -se 'length == 1 and (.[0] |
            (.status | IN("ahead", "identical", "behind", "diverged")) and
            (.behind_by | type == "number") and
            all([.base_commit.sha, .merge_base_commit.sha][]; test("^[0-9a-f]{40}$"))
        )' branch.json >/dev/null 2>&1; then
        echo "FAIL: $VERSION: cannot verify $repo/$branch on GitHub ($url)." | tee -a "$FAILURE_FILE"
        return 1
    fi

    if ! jq -e '(.status == "ahead" or .status == "identical") and
        .behind_by == 0 and .base_commit.sha == .merge_base_commit.sha' branch.json >/dev/null; then
        echo "FAIL: $VERSION: RC commit is not on $repo/$branch ($url)." | tee -a "$FAILURE_FILE"
        return 1
    fi

    echo "PASS: $VERSION: RC commit is on $repo/$branch."
)

verify_releases () {
    RELEASES_FILE="releases"
    printf '\n==== VERIFY RELEASES FOR Product: %s Version Prefix: %s Version Suffix: %s: ====\n' "${PRODUCT}" "${VERSION_PREFIX}" "${VERSION_SUFFIX}"

    if [ "${PRODUCT}" = "rke2" ]; then
        RELEASES_URL="https://api.github.com/repos/rancher/rke2/releases"
    else
        RELEASES_URL="https://api.github.com/repos/k3s-io/k3s/releases"
    fi

    if echo "${VERSION_PREFIX}" | grep -q "rc"; then
        debug_log "curl -s -H \"Accept: application/vnd.github+json\" ${RELEASES_URL} | jq '.[].tag_name' | grep ${VERSION_PREFIX} | grep ${VERSION_SUFFIX}"
        curl -s -H "Accept: application/vnd.github+json" "${RELEASES_URL}" | jq '.[].tag_name' | grep "${VERSION_PREFIX}" | grep "${VERSION_SUFFIX}" | tee -a "${RELEASES_FILE}"
    else
        debug_log "curl -s -H \"Accept: application/vnd.github+json\" ${RELEASES_URL} | jq '.[].tag_name' | grep ${VERSION_PREFIX} | grep ${VERSION_SUFFIX} | grep -v \"rc\""
        curl -s -H "Accept: application/vnd.github+json" "${RELEASES_URL}" | jq '.[].tag_name' | grep "${VERSION_PREFIX}" | grep "${VERSION_SUFFIX}" | grep -v "rc" | tee -a "${RELEASES_FILE}"
    fi

    RELEASES_COUNT=$(wc -l < "${RELEASES_FILE}")
    verify_count "${RELEASES_COUNT}" "1" "Release versions"

    rm -rf "${RELEASES_FILE}"
}

verify_release_asset_count_rke2 () {
    printf '\n==== VERIFY ASSET COUNT FOR RKE2 VERSION: %s: ====\n' "${VERSION}"
    debug_log "curl -sS -H \"Accept: application/vnd.github+json\" \"https://api.github.com/repos/rancher/rke2/releases/tags/${VERSION}\" | jq '.assets | length'"
    
    ASSET_COUNT=$(curl -sS -H "Accept: application/vnd.github+json" "https://api.github.com/repos/rancher/rke2/releases/tags/${VERSION}" | jq '.assets | length')
    verify_count "${ASSET_COUNT}" "74" "RKE2 release Asset count"
}

verify_release_asset_count_k3s () {
    printf '\n==== VERIFY ASSET COUNT FOR K3S VERSION: %s: ====\n' "${VERSION}"
    debug_log "curl -sS -H \"Accept: application/vnd.github+json\" \"https://api.github.com/repos/k3s-io/k3s/releases/tags/${VERSION}\" | jq '.assets | length'"
    
    ASSET_COUNT=$(curl -sS -H "Accept: application/vnd.github+json" "https://api.github.com/repos/k3s-io/k3s/releases/tags/${VERSION}" | jq '.assets | length')
    verify_count "${ASSET_COUNT}" "16" "K3S release Asset count"
}

verify_asset_count_rke2_packaging () {
     # expect 60 cause 2 assets are the zipped and tar.gz source code
    EXPECTED_ASSETS_COUNT="${EXPECTED_ASSETS_COUNT:-60}"

    printf '\n==== VERIFY RKE2 PACKAGING ASSETS FOR RKE2 VERSION: %s ====\n' "${VERSION}"

    # matching-refs returns every <version>.testing.N tag unpaged; the highest N wins (numeric sort).
    # An HTTP error, network failure or unexpected JSON is a failed lookup; only [] means no tag.
    REFS_URL="https://api.github.com/repos/rancher/rke2-packaging/git/matching-refs/tags/$(printf '%s' "${VERSION}" | sed 's/+/%2B/g').testing."
    debug_log "curl -fsS --max-time 30 -H \"Accept: application/vnd.github+json\" \"${REFS_URL}\" | jq -e 'arrays | map(.ref)'"
    if ! REFS=$(curl -fsS --max-time 30 -H "Accept: application/vnd.github+json" "${REFS_URL}") ||
      ! REFS=$(printf '%s' "${REFS}" | jq -e 'arrays | map(.ref)'); then
        echo "FAIL: ${VERSION}: GitHub API lookup failed for the packaging tags (${REFS_URL})." | tee -a "${FAILURE_FILE}"
        return
    fi
    # Only <version>.testing.<number> exactly: never a longer version that shares the prefix.
    TAG=$(printf '%s' "${REFS}" | jq -r '.[] | ltrimstr("refs/tags/")' \
      | awk -v p="${VERSION}.testing." 'index($0, p) == 1 { n = substr($0, length(p) + 1); if (n ~ /^[0-9]+$/) print n " " $0 }' \
      | sort -n | tail -1 | cut -d' ' -f2)
    debug_log "TAG: ${TAG}"

    if [ -z "${TAG}" ]; then
        echo "FAIL: ${VERSION}: packaging release tag not found (looking for ${VERSION}.testing.N)." | tee -a "${FAILURE_FILE}"
        echo "Please ensure the version is correct and the release exists." | tee -a "${FAILURE_FILE}"
        return
    fi

    ENCODED_TAG=$(printf '%s' "${TAG}" | sed 's/+/%2B/g')
    RELEASE_URL="https://api.github.com/repos/rancher/rke2-packaging/releases/tags/${ENCODED_TAG}"
    debug_log "curl -fsS --max-time 30 -H \"Accept: application/vnd.github+json\" \"${RELEASE_URL}\" | jq -e '.assets | arrays | length'"
    if ! RELEASE=$(curl -fsS --max-time 30 -H "Accept: application/vnd.github+json" "${RELEASE_URL}") ||
      ! ASSET_COUNT=$(printf '%s' "${RELEASE}" | jq -e '.assets | arrays | length'); then
        echo "FAIL: ${VERSION}: GitHub API lookup failed for release ${TAG} (${RELEASE_URL})." | tee -a "${FAILURE_FILE}"
        return
    fi

    verify_count "${ASSET_COUNT}" "${EXPECTED_ASSETS_COUNT}" "RKE2 packaging assets (${TAG})"
}

verify_rke2_packaging () {
    RKE2_PKG_FILE="rke2_pkg"
    
    printf '\n==== SELINUX RKE2 PACKAGING CHECK For Product: %s Version Prefix: %s Version Suffix: %s: ====\n' "${PRODUCT}" "${VERSION_PREFIX}" "${VERSION_SUFFIX}"

    for p in 1 2 3; do
        if echo "${VERSION_PREFIX}" | grep -q "rc"; then
            debug_log "curl -s -H \"Accept: application/vnd.github+json\" https://api.github.com/repos/rancher/rke2-packaging/tags\?page=${p}\&per_page=100 | jq '.[].name' >> ${RKE2_PKG_FILE}"
            curl -s -H "Accept: application/vnd.github+json" https://api.github.com/repos/rancher/rke2-packaging/tags\?page="${p}"\&per_page=100 | jq '.[].name' >> "${RKE2_PKG_FILE}" 2>&1
        else
            debug_log "curl -s -H \"Accept: application/vnd.github+json\" https://api.github.com/repos/rancher/rke2-packaging/tags\?page=${p}\&per_page=100 | jq '.[].name' >> ${RKE2_PKG_FILE}"
            curl -s -H "Accept: application/vnd.github+json" https://api.github.com/repos/rancher/rke2-packaging/tags\?page="${p}"\&per_page=100 | jq '.[].name' >> "${RKE2_PKG_FILE}" 2>&1
        fi
    done

    if echo "${VERSION_PREFIX}" | grep -q "rc"; then
        debug_log "grep -c \"${VERSION_PREFIX}.*${VERSION_SUFFIX}\" \"${RKE2_PKG_FILE}\""
        CHANNEL_COUNT=$(grep -c "${VERSION_PREFIX}.*${VERSION_SUFFIX}" "${RKE2_PKG_FILE}")
        OUTPUT=$(grep "${VERSION_PREFIX}.*${VERSION_SUFFIX}" "${RKE2_PKG_FILE}")
    else
        debug_log "grep \"${VERSION_PREFIX}.*${VERSION_SUFFIX}\" \"${RKE2_PKG_FILE}\" | grep -vc \"rc\""
        CHANNEL_COUNT=$(grep "${VERSION_PREFIX}.*${VERSION_SUFFIX}" "${RKE2_PKG_FILE}" | grep -vc "rc")
        OUTPUT=$(grep "${VERSION_PREFIX}.*${VERSION_SUFFIX}" "${RKE2_PKG_FILE}" | grep -v "rc")
    fi

    debug_log "\nOutput:\n ${OUTPUT}"
    verify_count  "${CHANNEL_COUNT}" "1" "RKE2 packaging versions"
    
    rm -rf "${RKE2_PKG_FILE}"
}

set_url() { 
    if echo "${VERSION_PREFIX}" | grep -q "rc"; then
        PRIME_URL="${PRIME_RC_REGISTRY%/}"
    else 
        PRIME_URL="docker://registry.rancher.com/rancher" 
    fi
}

verify_registry_tags () {
    REGISTRY_REPOSITORY="$1"
    REGISTRY_DESCRIPTION="$2"
    REGISTRY_URL="${PRIME_URL}/${REGISTRY_REPOSITORY}"
    debug_log "skopeo --command-timeout 60s list-tags ${REGISTRY_URL}"
    if ! skopeo --command-timeout 60s list-tags "$REGISTRY_URL" > registry_tags.json; then
        echo "FAIL: ${VERSION}: cannot list ${REGISTRY_URL}." | tee -a "$FAILURE_FILE"
        return
    fi

    if ! jq -r --arg version "${VERSION_PREFIX}-${VERSION_SUFFIX}" '
      .Tags[] | select(. == $version)
    ' registry_tags.json > registry_matches.txt; then
        echo "FAIL: ${VERSION}: invalid tag response from ${REGISTRY_URL}." | tee -a "$FAILURE_FILE"
        return
    fi
    cat registry_matches.txt
    REGISTRY_COUNT=$(wc -l < registry_matches.txt)
    if [ "$REGISTRY_COUNT" -eq 1 ]; then
        echo "PASS: ${REGISTRY_DESCRIPTION} Count is ${REGISTRY_COUNT}."
    else
        echo "FAIL: ${VERSION}: Expected exactly one ${REGISTRY_DESCRIPTION} tag but got ${REGISTRY_COUNT}." | tee -a "$FAILURE_FILE"
    fi
}

verify_prime_registry () {
    printf '\n==== VERIFY PRIME REGISTRY FOR Product: %s Version: %s ====\n' "$PRODUCT" "$VERSION"
    set_url
    if [ "$PRODUCT" = rke2 ]; then
        verify_registry_tags rke2-runtime "RKE2 Runtime(in prime registry)"
    fi
    verify_registry_tags "system-agent-installer-${PRODUCT}" "System Agent Installer for ${PRODUCT} (in prime registry)"
    verify_registry_tags "${PRODUCT}-upgrade" "${PRODUCT}-upgrade (in prime registry)"
}

lts_download () {
    debug_log "GET $1"
    curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
        --connect-timeout 10 --max-time 120 --retry 2 --retry-max-time 150 --output "$2" "$1" || {
        echo "FAIL: download $1" >&2
        return 1
    }
}

lts_child_url () {
    case "$2" in
        ''|/*|*[!a-zA-Z0-9._~+/-]*)
            echo "Invalid repository location: $2" >&2
            return 1
            ;;
    esac
    case "/$2/" in
        *'/../'*|*'/./'*|*'//'*)
            echo "Invalid repository location: $2" >&2
            return 1
            ;;
    esac
    printf '%s%s\n' "$1" "$2"
}

lts_verify_file () (
    printf '%s\n' "$2" | LC_ALL=C grep -Eq '^[[:xdigit:]]{64}$' || {
        echo "Missing or invalid SHA256 for $1" >&2
        return 1
    }
    printf '%s\n' "$3" | grep -Eq '^[0-9]+$' || return 1
    size=$(wc -c < "$1") || return 1
    if [ "$size" -ne "$3" ]; then
        echo "Size mismatch: $1" >&2
        return 1
    fi

    if command -v sha256sum >/dev/null 2>&1; then
        digest=$(sha256sum "$1") || return 1
    else
        digest=$(shasum -a 256 "$1") || return 1
    fi
    expected=$(printf '%s' "$2" | tr 'A-F' 'a-f')
    if [ "${digest%% *}" != "$expected" ]; then
        echo "SHA256 mismatch: $1" >&2
        return 1
    fi
)

lts_verify_index () (
    base="${LTS_ARTIFACT_BASE_URL%/}/rke2/$(printf '%s' "$VERSION" | sed 's/+/%2B/')/"
    raw_base="${LTS_ARTIFACT_BASE_URL%/}/rke2/$VERSION/"
    lower_base=$(printf '%s' "$base" | sed 's/%2B/%2b/')
    lts_download "$1" lts/index.html || return 1
    xmllint --html --recover --nonet --xpath \
        "//a[starts-with(@href, '$base') or starts-with(@href, '$raw_base') or starts-with(@href, '$lower_base')]/@href" \
        lts/index.html > lts/links 2>/dev/null || {
        echo "Missing artifact links for $VERSION" >&2
        return 1
    }
    tr '"' '\n' < lts/links | sed 's/%2[bB]/+/g' | awk -v prefix="$raw_base" '
        index($0, prefix) == 1 {
            name = substr($0, length(prefix) + 1)
            if (name ~ /^[[:alnum:]_.+-]+$/) print name
        }
    ' | sort -u > lts/artifacts

    for arch in amd64 arm64; do
        manifest="sha256sum-$arch.txt"
        if ! grep -Fxq "$manifest" lts/artifacts; then
            echo "Missing $manifest" >&2
            return 1
        fi
        lts_download "$base$manifest" "lts/$manifest" || return 1
        LC_ALL=C awk '
            NF != 2 || length($1) != 64 || $1 ~ /[^[:xdigit:]]/ { exit 1 }
            {
                name = $2
                sub(/^\*/, "", name)
                if (name !~ /^[[:alnum:]_.+-]+$/ || seen[name]++) exit 1
                print name
                count++
            }
            END { if (!count) exit 1 }
        ' "lts/$manifest" > lts/manifest-files || {
            echo "Invalid or empty $manifest" >&2
            return 1
        }
        for required in "rke2.linux-$arch" "rke2.linux-$arch.tar.gz" "rke2-images.linux-$arch.tar.zst"; do
            if ! grep -Fxq "$required" lts/manifest-files; then
                echo "Missing $required in $manifest" >&2
                return 1
            fi
        done
        while IFS= read -r name; do
            if ! grep -Fxq "$name" lts/artifacts; then
                echo "Not indexed: $name" >&2
                return 1
            fi
        done < lts/manifest-files
    done
    echo "PASS: $VERSION: $(wc -l < lts/artifacts) indexed artifacts; amd64/arm64 manifests match (tarball payloads not downloaded)."
)

lts_repository_index () {
    debug_log "GET $1"
    status=$(curl --silent --show-error --location --proto '=https' --proto-redir '=https' \
        --connect-timeout 10 --max-time 120 --retry 2 --retry-max-time 150 \
        --write-out '%{http_code}' --output "$2" "$1") || {
        echo "FAIL: repository request $1" >&2
        return 1
    }

    case "$status" in
        200) return 0 ;;
        404) echo "Repository not found (HTTP 404): $1" >&2; return 2 ;;
        *) echo "FAIL: repository request $1 (HTTP $status)" >&2; return 1 ;;
    esac
}

lts_repository () (
    base=$1
    directory=$2
    mkdir -p "$directory" || return 1
    lts_repository_index "${base}repodata/repomd.xml" "$directory/repomd.xml" || return $?
    lts_download "${base}repodata/repomd.xml.asc" "$directory/repomd.xml.asc" || return 1
    gpgv --homedir "$WORK_DIR/lts" --keyring "$WORK_DIR/lts/keyring.gpg" \
        "$directory/repomd.xml.asc" "$directory/repomd.xml" || return 1

    primary="/*[local-name()='repomd']/*[local-name()='data'][@type='primary']"
    count=$(xmllint --nonet --xpath "count($primary)" "$directory/repomd.xml") || return 1
    if [ "$count" != 1 ]; then
        echo "Expected one primary metadata entry: $base" >&2
        return 1
    fi
    location=$(xmllint --nonet --xpath "string($primary/*[local-name()='location']/@href)" "$directory/repomd.xml") || return 1
    checksum=$(xmllint --nonet --xpath "string($primary/*[local-name()='checksum'][@type='sha256'])" "$directory/repomd.xml") || return 1
    size=$(xmllint --nonet --xpath "string($primary/*[local-name()='size'])" "$directory/repomd.xml") || return 1
    url=$(lts_child_url "$base" "$location") || return 1
    lts_download "$url" "$directory/primary.xml.gz" || return 1
    lts_verify_file "$directory/primary.xml.gz" "$checksum" "$size" || return 1
    gzip -dc "$directory/primary.xml.gz" > "$directory/primary.xml" || return 1

    primary_root="/*[local-name()='metadata' and namespace-uri()='http://linux.duke.edu/metadata/common']"
    count=$(xmllint --nonet --xpath "count($primary_root)" "$directory/primary.xml") || return 1
    if [ "$count" != 1 ]; then
        echo "Invalid primary metadata root or namespace: $url (expected metadata in http://linux.duke.edu/metadata/common)" >&2
        return 1
    fi

    echo "PASS: signed repository and primary metadata: $base"
)

lts_rpm () (
    base=$1
    directory=$2
    package=$3
    count=$(xmllint --nonet --xpath "count($package)" "$directory/primary.xml") || return 1
    if [ "$count" != 1 ]; then
        echo "Expected one matching RPM in $base: $package (found $count)" >&2
        return 1
    fi
    location=$(xmllint --nonet --xpath "string($package/*[local-name()='location']/@href)" "$directory/primary.xml") || return 1
    checksum=$(xmllint --nonet --xpath "string($package/*[local-name()='checksum'][@type='sha256'])" "$directory/primary.xml") || return 1
    size=$(xmllint --nonet --xpath "string($package/*[local-name()='size']/@package)" "$directory/primary.xml") || return 1
    url=$(lts_child_url "$base" "$location") || return 1
    lts_download "$url" "$directory/package.rpm" || return 1
    lts_verify_file "$directory/package.rpm" "$checksum" "$size" || return 1
    rm -f "$directory/package.rpm" || return 1
    echo "PASS: RPM size/SHA256: $url"
)

lts_select_repository () {
    repo_arch=${1##*/}

    # Return base/channel to the caller so the common repository uses the same channel.
    for channel in $channels; do
        for suffix in prime/ ''; do
            base="$host/rke2/$channel/$minor/$1/$suffix"
            if lts_repository "$base" lts/repo; then
                package="/*[local-name()='metadata']/*[local-name()='package'][(*[local-name()='name']='rke2-agent' or *[local-name()='name']='rke2-common' or *[local-name()='name']='rke2-server') and *[local-name()='arch']='$repo_arch' and *[local-name()='version']/@ver='$rpm_version']"
                count=$(xmllint --nonet --xpath "count($package)" lts/repo/primary.xml) || return 1
                if [ "$count" != 0 ]; then
                    # Select partial matches too: missing companion RPMs must fail, not fall back.
                    return 0
                fi

                echo "Version $VERSION ($repo_arch) not present in $base" >&2
            else
                result=$?
                if [ "$result" -ne 2 ]; then
                    return 1
                fi
            fi
        done
    done

    echo "NOT VERIFIED: RPMs for $VERSION ($1) were not found in the checked repositories. This does not establish whether publication is expected." >&2
    return 1
}

rpm_keyring () {
    mkdir -m 700 -p lts || return 1
    lts_download "$1/public.key" lts/public.key || return 1
    gpg --homedir "$WORK_DIR/lts" --batch --yes --dearmor --output lts/keyring.gpg lts/public.key
}

# $1 url $2 size in the signed metadata
verify_rpm_available () (
    response=$(curl --fail --silent --show-error --location --head --proto '=https' --proto-redir '=https' \
        --connect-timeout 10 --max-time 60 --retry 2 --output /dev/null \
        --write-out '%{http_code} %header{content-length}' "$1") || {
        echo "RPM listed but not downloadable: $1" >&2
        return 1
    }
    status=${response%% *}
    length=${response#* }

    if [ "$status" != 200 ]; then
        echo "RPM listed but not downloadable (HTTP $status): $1" >&2
        return 1
    fi
    # Servers may omit Content-Length, and curl before 7.84 cannot print it.
    case "$length" in
        ''|*[!0-9]*) return 0 ;;
    esac
    if [ "$length" != "$2" ]; then
        echo "RPM size is $length, signed metadata says $2: $1" >&2
        return 1
    fi
)

verify_rpm_repository () (
    base=$1
    arch=$2
    lts_repository "$base" rpm || return 1

    for name in rke2-common rke2-server rke2-agent; do
        package="/*[local-name()='metadata']/*[local-name()='package'][*[local-name()='name']='$name' and *[local-name()='arch']='$arch' and *[local-name()='version']/@ver='$rpm_version']"
        count=$(xmllint --nonet --xpath "count($package)" rpm/primary.xml) || return 1
        if [ "$count" = 0 ]; then
            echo "$name $rpm_version ($arch) is not in $base" >&2
            return 1
        fi

        # A rebuilt package (rel 0 and 1) has more than one file.
        while [ "$count" -gt 0 ]; do
            location=$(xmllint --nonet --xpath "string(($package)[$count]/*[local-name()='location']/@href)" rpm/primary.xml) || return 1
            size=$(xmllint --nonet --xpath "string(($package)[$count]/*[local-name()='size']/@package)" rpm/primary.xml) || return 1
            url=$(lts_child_url "$base" "$location") || return 1
            verify_rpm_available "$url" "$size" || return 1
            count=$((count - 1))
        done
    done
)

# Every repository the installer can pick, community and Prime, in each requested channel.
verify_rpm_repositories () {
    printf '\n==== VERIFY RPM REPOSITORIES FOR RKE2 VERSION: %s ====\n' "${VERSION}"
    rpm_channels=${RPM_CHANNELS:-testing}
    case "${VERSION}" in
        *-rc*) rpm_channels=testing ;;
    esac
    # grep matches line by line, so a second line must be refused first.
    if [ "$(printf '%s' "$rpm_channels" | tr -d '\r\n')" != "$rpm_channels" ] ||
        ! printf '%s\n' "$rpm_channels" | grep -Eq '^(testing|latest|stable)(,(testing|latest|stable))*$'; then
        echo "FAIL: ${VERSION}: invalid RPM_CHANNELS: ${rpm_channels}." | tee -a "${FAILURE_FILE}"
        return
    fi
    minor=$(printf '%s' "${VERSION#v}" | cut -d. -f1,2)
    rpm_version=$(printf '%s' "${VERSION#v}" | tr '+-' '~~')

    for channel in $(printf '%s' "$rpm_channels" | tr ',' ' '); do
        host=https://rpm.rancher.io
        if [ "$channel" = testing ]; then
            host=https://rpm-testing.rancher.io
        fi
        if ! rpm_keyring "$host" 2> rpm_errors; then
            echo "FAIL: ${VERSION}: cannot load the ${channel} RPM key: $(cat rpm_errors)" | tee -a "${FAILURE_FILE}"
            continue
        fi

        for distro in centos/8 centos/9 centos/10 slemicro microos; do
            for arch in x86_64 aarch64; do
                for prime in '' prime/; do
                    base="$host/rke2/$channel/$minor/$distro/$arch/$prime"
                    if verify_rpm_repository "$base" "$arch" > /dev/null 2> rpm_errors; then
                        echo "PASS: ${channel} RPMs: ${base}"
                    else
                        echo "FAIL: ${VERSION}: ${channel} RPMs: ${base}: $(tail -1 rpm_errors)" | tee -a "${FAILURE_FILE}"
                    fi
                done
            done
        done
    done
}

verify_lts_artifacts () (
    printf '%s\n' "$VERSION" | grep -Eq '^v1\.[0-9]+\.[0-9]+(-rc[0-9]+)?\+rke2r[0-9]+$' || {
        echo "Invalid RKE2 LTS release tag: $VERSION" >&2
        return 1
    }
    targets=${LTS_RPM_TARGETS:-slemicro/x86_64}
    target_pattern='(slemicro|microos|centos/(7|8|9|10))/(x86_64|aarch64)'
    printf '%s\n' "$targets" | grep -Eq "^$target_pattern(,$target_pattern)*$" || {
        echo "Invalid LTS_RPM_TARGETS: $targets" >&2
        return 1
    }
    for tool in curl xmllint gpg gpgv gzip; do
        if ! command -v "$tool" >/dev/null 2>&1; then
            echo "Missing dependency: $tool" >&2
            return 1
        fi
    done

    host=https://rpm.rancher.io
    channels='latest stable'
    index="${LTS_ARTIFACT_BASE_URL%/}/"
    case "$VERSION" in
        *-rc*)
            host=https://rpm-testing.rancher.io
            channels=testing
            index="${LTS_ARTIFACT_BASE_URL%/}/index-prerelease.html"
            ;;
    esac
    minor=$(printf '%s' "${VERSION#v}" | cut -d. -f1,2)
    rpm_version=$(printf '%s' "${VERSION#v}" | tr '+-' '~~')
    mkdir -m 700 -p lts || return 1
    lts_verify_index "$index" || return 1
    rpm_keyring "$host" || return 1
    printf '%s\n' "$targets" | tr ',' '\n' | sort -u > lts/targets
    : > lts/common-checked

    while IFS= read -r target; do
        distro=${target%/*}
        arch=${target##*/}
        lts_select_repository "$target" || return 1
        for name in rke2-agent rke2-common rke2-server; do
            package="/*[local-name()='metadata']/*[local-name()='package'][*[local-name()='name']='$name' and *[local-name()='arch']='$arch' and *[local-name()='version']/@ver='$rpm_version']"
            lts_rpm "$base" lts/repo "$package" || return 1
        done
        if grep -Fxq "$channel/$distro" lts/common-checked; then
            continue
        fi
        common="$host/rke2/$channel/common/$distro/noarch/"
        lts_repository "$common" lts/common || return 1
        policies="/*[local-name()='metadata']/*[local-name()='package'][*[local-name()='name']='rke2-selinux' and *[local-name()='arch']='noarch']"
        # Select the newest-built policy; dependency solving requires an install test.
        latest="(${policies}[not(*[local-name()='time']/@build < $policies/*[local-name()='time']/@build)])[1]"
        lts_rpm "$common" lts/common "$latest" || return 1
        printf '%s\n' "$channel/$distro" >> lts/common-checked
    done < lts/targets
    echo "PASS: requested LTS artifact checks. Installation and tarball payload integrity were not tested."
)

verify_lts () {
    if verify_lts_artifacts 2> "$WORK_DIR/lts-errors"; then
        cat "$WORK_DIR/lts-errors" >&2
    else
        echo "FAIL: ${VERSION}: LTS artifact/index or RPM verification failed." | tee -a "$FAILURE_FILE"
        tee -a "$FAILURE_FILE" < "$WORK_DIR/lts-errors" >&2
    fi
    verify_prime_registry
}

# Main script execution starts here
# Sourced by release_checks_test.sh: define the functions only.
if [ -n "${RELEASE_CHECKS_FUNCTIONS_ONLY:-}" ]; then
    # shellcheck disable=SC2317 # exit is reached when the script is run instead of sourced
    return 0 2>/dev/null || exit 0
fi

run_checks () (
    VERSIONS=$(echo "${INPUT}" | tr "," "\n")
    for VERSION in $VERSIONS
    do
        # The version goes into URLs and patterns: only a release tag is accepted.
        if ! printf '%s' "${VERSION}" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-rc[0-9]+)?\+(rke2r|k3s)[0-9]+$'; then
            echo "FAIL: ${VERSION}: not a release tag (vX.Y.Z[-rcN]+rke2rN or +k3sN)." | tee -a "${FAILURE_FILE}"
            continue
        fi
        printf "==========================================================================
            TESTING VERSION: %s
    ==========================================================================\n" "${VERSION}"
        if echo "${VERSION}" | grep -q "rke2"; then
            PRODUCT="rke2"
        else
            PRODUCT="k3s"
        fi

        VERSION_PREFIX=$(echo "${VERSION}" | cut -d+ -f1)
        VERSION_SUFFIX=$(echo "${VERSION}" | cut -d+ -f2) # Values will be rke2r1/rke2r2/k3s1/k3s2
    
        echo "Version under test: ${VERSION} ; Prefix: ${VERSION_PREFIX} Suffix: ${VERSION_SUFFIX}"

        if [ "${LTS}" = "true" ]; then
            require_endpoint LTS_ARTIFACT_BASE_URL "${LTS_ARTIFACT_BASE_URL}" https || exit 1
        fi
        case "$VERSION_PREFIX" in
            *-rc*)
                require_endpoint PRIME_RC_REGISTRY "${PRIME_RC_REGISTRY}" docker || exit 1
                verify_rc_branch || continue
                ;;
        esac

        if [ "${LTS}" = "false" ]; then
            verify_system_agent_installers
            verify_upgrade_images
            verify_releases
            if [ "${PRODUCT}" = "rke2" ]; then
                verify_rke2_packaging
                verify_release_asset_count_rke2
                verify_asset_count_rke2_packaging
                verify_rpm_repositories
            else
                verify_release_asset_count_k3s
            fi
            verify_prime_registry
        else
            verify_lts
        fi

        printf "===================== DONE ==========================\n"
    done

    if [ -f "$FAILURE_FILE" ]; then
        printf "==========================================================================
                            FAILURE SUMMARY
    ==========================================================================\n"
        cat "${FAILURE_FILE}"
        printf "===================== DONE ==========================\n"
        echo "Found failures. Exiting with status 1"
        rm -rf "${FAILURE_FILE}"
        exit 1
    fi

    rm -rf "${FAILURE_FILE}"
)

# Keep tool diagnostics behind the redactor without losing the checks exit status.
{
    run_checks
    printf '%s\n' "$?" > "$WORK_DIR/status"
} 2>&1 | redact_output || exit 1

if [ ! -s "$WORK_DIR/status" ]; then
    echo "FAIL: release checks ended without a status."
    exit 1
fi
exit "$(cat "$WORK_DIR/status")"
