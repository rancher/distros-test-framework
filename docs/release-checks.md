# Release artifact checks

Use `scripts/release_checks.sh` locally or dispatch **Run Release Checks**.
Install `curl`, `jq`, `skopeo`, GnuPG (`gpg`), `gpgv`, `gzip`, `xmllint`
(`libxml2-utils` on Ubuntu) and `sha256sum` or `shasum` first.
The script uses temporary directories and removes downloaded RPMs after verification.

## Choose the publication type

| Publication | Workflow input | Local command |
| --- | --- | --- |
| Public K3s/RKE2 | `k3s_versions` / `rke2_versions` | `sh scripts/release_checks.sh -v 'v1.37.2+rke2r1' -d` |
| Prime-only/LTS RKE2 | `rke2_lts_versions` | `sh scripts/release_checks.sh -l 'v1.32.13-rc1+rke2r3' -d` |

Inputs accept comma-separated versions. Do not put a Prime-only release in
`rke2_versions`: public Docker Hub/GitHub checks cannot find its Prime-only
artifacts. The release suffix alone does not determine whether a release is LTS.

## Public RKE2 RPMs

With `-v`, the script checks the community and `/prime/` repositories of EL 8, 9 and 10,
`slemicro` and `microos` for x86_64 and aarch64. For each repository it verifies the signature
and metadata checksum, requires `rke2-common`, `rke2-server` and `rke2-agent` of the exact
version, and sends a HEAD request for each RPM: the answer must be HTTP 200 and, when the
server reports a size, match the signed metadata. It does not download or install the RPMs.

RCs use the `testing` channel. GAs also default to `testing`, the first channel published.
Set `RPM_CHANNELS`, or the workflow input `rke2_rpm_channels`, to check the others:

```sh
RPM_CHANNELS=latest,stable sh scripts/release_checks.sh -v 'v1.37.4+rke2r1' -d
```

## RC release branch

Before checking artifacts, the script asks GitHub whether the RC commit is in
the history of `release-X.Y` for that product. The branch may have advanced
since tagging. For example, RKE2 `v1.37.4-rc3+rke2r1` fails because its commit
is missing from `release-1.37`. The check accepts a commit shared by multiple
branches if it belongs to the expected release branch.

If GitHub cannot verify the comparison or the branch lacks the commit, the
script skips artifacts for that RC, checks the remaining tags, and exits with
status 1. This applies to public and LTS RCs. GA tags skip this check.

## Private endpoint configuration

Configure these Actions secrets in the repository running the workflow (including
forks), or export the same environment variables locally from private configuration:

| Variable / secret | Required for | Value shape |
| --- | --- | --- |
| `LTS_ARTIFACT_BASE_URL` | All `-l` checks | `https://<artifact-host>`; root containing the index and `rke2/` |
| `PRIME_RC_REGISTRY` | Any RC, with `-v` or `-l` | `docker://<registry-host>/<namespace>` |

Use the endpoints supplied by the release publisher. There are no embedded
private defaults; missing or invalid configuration fails before checking that
version. Public GA checks with `-v` need neither setting. Endpoint values must
not contain credentials, query strings or fragments.

The script masks configured endpoints and their hostnames in combined stdout and
stderr, including debug commands, tool errors and the failure summary, while
preserving the validation exit status. Do not run it with shell tracing (`sh -x`)
or print the environment. Do not copy real endpoints, AMI IDs, IPs or node names
into public documentation, examples or validation comments; use placeholders.
Existing commit history and previously published logs are not rewritten by this
change.

## LTS coverage

- Match artifact links for the exact release in the Prime index. Fetch both
  architecture SHA256 manifests and require their files to be indexed, including
  Linux binaries, tarballs and compressed airgap images. HTML formatting and nearby
  versions do not count as artifacts.
- Check runtime, system-agent-installer and upgrade image tags in the Prime registry.
  Failed registry queries fail the check even if they produced partial output.
- Check `rke2-agent`, `rke2-common` and `rke2-server` of the exact requested version
  and architecture in each selected RPM repository. Verify repository signatures
  with the HTTPS-published Rancher key, primary metadata SHA256, then download each
  RPM and verify its size and SHA256. Also verify the common repository and its most
  recently built `rke2-selinux` artifact.

RPM repositories are discovered during each run from these known locations:

- RC: `rpm-testing.rancher.io/rke2/testing/<minor>/<target>/`.
- GA: `rpm.rancher.io/rke2/latest/<minor>/<target>/`, then the corresponding
  `stable` channel. GA checks never fall back to testing artifacts.

For each channel, check the `/prime/` layout first, then the ordinary repository.
Verify repository signatures and primary metadata, including the `metadata` root
in the `http://linux.duke.edu/metadata/common` namespace, before selecting a
repository containing the exact requested RPM version and architecture. A 200
response or a nearby version is insufficient. A repository containing only some
of the required RPMs fails validation; it cannot be bypassed by falling back to
another repository.
Common SELinux repositories use the selected channel and do not have `/prime`.

Only HTTP 404 or verified metadata without the requested version allows trying
the next location. Network errors, HTTP 403/5xx, invalid signatures and corrupt
metadata fail. If no candidate contains the version, report **NOT VERIFIED** and
exit nonzero, preserving the other artifact/registry results. Absence alone does
not establish whether RPM publication was expected or whether the release is
defective; confirm that with the publisher. The script cannot discover arbitrary
new locations that have not been added to its known candidates.

On 2026-11-13, the RC `v1.32.13-rc1+rke2r3` passed full RPM verification.
For GA `v1.32.13+rke2r2`, both `slemicro/x86_64/prime/` paths returned 404;
the ordinary `latest` and `stable` signed repositories contained `rke2r1`, not
the requested `rke2r2`. GA RPM coverage for that release remains unverified.

The default RPM target is **`slemicro/x86_64`**, not every supported platform.
Set workflow input `rke2_lts_rpm_targets`, or locally:

```sh
LTS_RPM_TARGETS=slemicro/x86_64,slemicro/aarch64 \
  sh scripts/release_checks.sh -l 'v1.32.13-rc1+rke2r3' -d
```

Supported target syntax is `slemicro`, `microos` or `centos/7` through `centos/10`,
followed by `/x86_64` or `/aarch64`. Select only targets expected for that release.
A missing repository, package, signature or checksum fails; older LTS releases
without Prime RPM publication no longer pass this expanded check.

This is publication validation. It does **not** install RPMs, solve dependencies,
exercise the cluster, download container layers or verify large tarball payloads.
RPM payload integrity is verified against signed repository metadata; the script
does not separately run `rpmkeys` against each package's embedded signature.

## Local checks

```sh
sh -n scripts/release_checks.sh
shellcheck scripts/release_checks.sh
sh scripts/release_checks_test.sh
```

Run the release command above to check published artifacts. All validation is in
the shell script; no Python helper or test file is required.
