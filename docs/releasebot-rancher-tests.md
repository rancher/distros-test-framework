# Release bot: the Rancher test cases (design draft)

Status: draft for review after the 2026-11 release. Nothing here is built yet.

## Goal

The goal is to automate the patch release's Qase Batch-4 "Rancher Prime" cases on each K3s/RKE2 RC,
with the evidence the cases ask for. The first implementation is a Community pilot; it does not
establish Prime coverage or mark Prime-only cases as passed. Prime release and staging runs follow
once their configurations, supported versions and evidence have been validated.

| Qase | Case | Today |
|---|---|---|
| 169 | Import Cluster and Upgrade | manual; the Jenkins its Qase case links (jenkinspoc, jenkins.int) no longer exist |
| 171 | Install on a Cluster | half automated: `<product>-deploy-rancher-*` installs Rancher on the RC; reboot and screenshots are manual |
| 173 | Provision Cluster | manual; `distros_qa/rancher-distros-job` exists but never ran on Mower |
| 176 | Take snapshot and restore a Provisioned Cluster | manual, needs 173's cluster |
| 195 | Check for KDM PRs against respective branches | manual |

## What exists

- Phase 5 of the release matrix runs `k3s-deploy-rancher-{community,prime-release,prime-staging}`
  (RKE2 has the rpm ones). They print `Rancher URL: https://<fqdn>/dashboard/?setup=<bootstrap
  password>` (`deployrancher.go`), so anyone who reads the console can log in as admin; the
  job's default `CHARTS_ARGS` is `bootstrapPassword=admin`, so the password is known anyway. Their
  `TEST_ARGS` pass no `-destroy`, whose default is false (the run's `destroy_policy`): Rancher
  stays up after the job.
- `rancher-distros-job` runs the `rancher/tests` Go automation (`TEST_PACKAGE=provisioning/...`,
  snapshot tests in the same repo) through `validation/Jenkinsfile.validation`. That pipeline binds
  `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` from Jenkins credentials, but writes `CONFIG`
  verbatim (`writeFile file: 'config.yaml', text: params.CONFIG`): the keys would have to sit in
  the build parameter, which is why the agent did not run it on 2026-11-25. Read on 2026-11-25:
  - `configure.sh` writes every bound credential (`AWS_*`, `ADMIN*`, `RANCHER_*`, `QASE_*`...) to
    `.env`, the container's `--env-file`; with `DEBUG` not `false` it runs `cat .env`, and
    `build.sh` runs `env | sort`.
  - `config.yaml` is not archived (only `results.xml`), but the image copies the workspace
    (`COPY . $WORKSPACE`, removed in `post`), and the workspace keeps `config.yaml` and `.env`.
  - shepherd reads the AWS keys only from the config file (`awsCredentials.accessKey`/`secretKey`,
    `CATTLE_TEST_CONFIG`), never from the environment.
- The bot already triggers jobs per RC and phase, reports them to Qase, and reads consoles.

## Design: the API acts, Playwright records

### 1. Credentials stay in Jenkins

The AWS config loader used here needs a config file, so the pipeline has to change. Build the
image before binding runtime credentials. Exclude `config.yaml`, `.env`, private SSH keys and
other generated credentials from the Docker build context; replacing `COPY .` with explicit
source paths avoids copying them accidentally. Deleting the workspace or image tag afterward
does not remove secrets already copied into build-cache layers.

After the build, `Jenkinsfile.validation` resolves placeholders in `CONFIG` from a fixed allowlist
of bound credentials (`accessKey: ${AWS_ACCESS_KEY_ID}` and the like). `rancher/tests`'s own
`validation/pipeline/Jenkinsfile.recurring` already does it (`config.replace('${AWS_ACCESS_KEY_ID}',
env.AWS_ACCESS_KEY_ID)`, with `AWS_SECRET_ACCESS_KEY`, `ADMIN_PASSWORD` and the AWS network
values): reuse the required placeholder names, writing substituted values with a YAML serializer
so password characters cannot change the config structure. Never evaluate `CONFIG` as shell code.
`adminToken` gets the same treatment, or the job logs in with the admin password (below).

Write these files with mode `0600` in a build-specific directory outside the build context, and
mount them read-only only for the test that needs them. Pass only required environment variables;
do not copy the current broad credential export into a new `.env`. Remove the secret-bearing
`cat .env` / `env | sort` debug paths. Jenkins masking is an additional guard, not the protection.
The pipeline's `post` removes the runtime files on success, failure or abort; they are never
archived. Apply the same runtime-only handling to the Playwright login.

### 1a. Rancher's admin login and the AWS cloud credential

173 and 176 store an AWS cloud credential in Rancher to create the nodes, so whoever logs in as
admin can read the keys. Today the bootstrap password is in the deploy job's console:

- the bootstrap password comes from a Jenkins credential (the chart's `bootstrapPassword`, today
  `admin` in `CHARTS_ARGS`), or the deploy job sets a new admin password right after the install;
  neither is ever printed;
- the cloud credential belongs to an IAM user limited to what the node driver needs;
- the Rancher of phase 6 lives only until the phase ends (teardown, below).

### 2. Phase 6 in the release matrix

After an RC's phase 5, the bot runs against that RC's Rancher (Community for the pilot). Persist
the owning build/run, provisioner state location and created cluster identifiers before moving
to another job. Pass a Rancher host without the bootstrap query string, and pass login credentials
through Jenkins bindings. Retention and cleanup are explicit even though today's deploy jobs
default to retaining their clusters.

1. **KDM** (169, 173, 176): `PUT /v3/settings/rke-metadata-config` with the `data.json` of the KDM PR
   for that Rancher line (`dev-v2.16`, `dev-v2.15`, `dev-v2.14`), then a refresh. The URL is the raw
   file at the PR head's commit SHA, not its branch (a push would change it); the SHA goes into the
   evidence and is the one 195 checked. The bot finds the PRs by title ("k3s November Patches") or
   the captain names them.
2. **173 provision** and **176 snapshot/restore**: `rancher-distros-job` with a `CONFIG` the bot
   fills: `rancher.host`, credentials as placeholders (1), and the RC as
   `k3sKubernetesVersion`/`rke2KubernetesVersion`. Disable per-test cleanup of retained resources
   (`cleanup: false` in the relevant configs). Save the provisioned cluster's identifier and
   pass its name as `rancher.clusterName` to the snapshot suite, which already supports an existing
   cluster. Capture 173's evidence while that cluster exists, then run 176 on the same cluster
   and capture its restore evidence before teardown. Missing handoff data must stop the dependent
   step rather than silently provision another cluster.
3. **169 import and upgrade**: a cluster on the previous GA (a version-bump-style job with
   `-destroy false`), registered through the Rancher API, then upgraded to the RC by setting the
   cluster's version. `rancher/tests` has the pieces, not the case:
   `validation/snapshot/{k3s,rke2}/snapshot_restore_k8s_upgrade_imported_test.go` imports a cluster
   (built by tfp-automation), upgrades it with `v3cluster.UpgradeV3Cluster`, then restores the
   snapshot back to the old version; 169 needs a test that ends on the RC. The upgrade needs the
   KDM from step 1 to list the RC.
4. **171 install**: the deploy job already proves the install. A DTF step reboots the instances
   (`TestRebootInstances`) and waits for Rancher; the Playwright job (3) then records the UI.
   The deploy result alone is not the final result for 171.
5. **Teardown**: run after evidence capture, and also on failure or cancellation. Delete only this
   run's downstream clusters through the API and verify their cloud resources are gone before
   destroying their Rancher. If deletion fails, retain the ownership record and Rancher for cleanup
   recovery, and report the failure. The node driver's instances are not in qa-infra's state.
   Imported nodes must be destroyed by the provisioner that created them: qa-infra for a DTF job,
   or tfp-automation if its helper is reused. Removing their Rancher registration is not teardown.

Each planned run must name the reviewed pipeline and test refs, exact `TEST_PACKAGE`, anchored
`GOTEST_TESTCASE` filter, topology, Rancher version and RC. Do not use `provisioning/...` without a
filter: it runs multiple suites, and `TestNodeDriver` alone includes parallel topologies, one with
8 nodes. Select one required topology and confirm that the filter runs the intended subtest.
The node budget includes the Rancher host cluster and downstream/imported clusters; it cannot be
stated as 6 nodes until these selections are fixed. Start with one compatible Rancher line per RC.

The job adapter must build the Rancher pipeline's parameters explicitly. It must not inherit DTF
defaults such as `INSTALL_VERSION` and `HOSTNAME_PREFIX`, which `rancher-distros-job` does not define.

### 2a. Qase has one reporting owner

The releasebot owns the final Batch-4 results in `K3SRKE2`, with an explicit mapping for
169/171/173/176/195 and the RC/Rancher variant actually tested. The Rancher pipeline uses
`QASE_TEST_RUN_ID`, and its reporter targets Rancher Manager's project and test-name mapping;
passing DTF's `QASE_RUN_ID` or renaming it does not provide this mapping.

Disable native Rancher reporting for these runs (leave `QASE_TEST_RUN_ID` empty), and disable DTF
reporting for the phase-5 jobs whose results the bot will aggregate. Consume test results and
evidence, then publish once the case's required steps are complete. In particular, 171 requires
install, reboot, Rancher recovery and UI evidence before PASS. Missing evidence, skipped steps or
an unsupported Prime configuration cannot become a PASS. Community pilot results stay separate
from Prime case results.

### 3. A Playwright evidence job

A small job (the official `mcr.microsoft.com/playwright` image) logs in to the Rancher URL and
saves screenshots: Cluster Management with the clusters and their versions, the provisioned
cluster's nodes and pods (no red elements, 173), Global Settings `rke-metadata-config` (the KDM in
use), and 171's UI back after the DTF step rebooted the instances. Capture them before cleanup;
the screenshots are build artifacts, and the bot attaches them to the corresponding Qase results.
Playwright only records: clicking through the UI to act breaks
whenever the UI changes between Rancher versions.

### 4. 195 from GitHub

For each Rancher line, the bot reads the KDM PR's `data.json` at the head SHA and checks it lists
the RCs' versions for that line, before phase 6 uses it. A missing or wrong version stops phase 6
for that line with the reason. Which RC belongs to which line needs a machine-readable source (the
support matrix is a web page): to decide.

## Order

1. 195: GitHub reads only, no infra or credentials, and phase 6 needs its answer.
2. Runtime-only credentials in `Jenkinsfile.validation`, a build context without secrets, and the
   admin login and cloud credential of 1a.
3. Pin the test refs, filters and topology; add the job adapter, retained-cluster handoff and cleanup
   on success/failure/cancellation. Run the Community pilot with native Qase reporting disabled.
4. Add Playwright capture before cleanup and the bot's case mapping and final Qase reporting.
5. 169 (import and upgrade): a test that ends on the RC.
6. Validate Prime release/staging configurations before reporting the corresponding Prime cases.

## Open questions

- Who owns `floatingman/rancher-tests`'s `feature/issue-592-unified-validation-pipeline` (the
  job's pipeline source), and does the change go there or to `rancher/tests`?
- The exact subtests and topology for 173/176, their node budget, and the Rancher versions to pin.
- Which Prime release/staging combinations each Batch-4 case requires after the Community pilot.
- The machine-readable source of which RC each Rancher line supports (195).
