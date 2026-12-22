# Test Setup Information/Requirements 

## Validating Cert Rotate

We need a split role setup for this test:
1 Etcd ONLY node
1 Control Plane ONLY node
1 Agent node

To set this up, please use the following in the tfvars file: 

```
no_of_server_nodes = 0  # This is for all roles server - etcd + control plane
no_of_worker_nodes = 1  # Agent node
split_roles        = true
etcd_only_nodes    = 1  # etcd only node count
etcd_cp_nodes      = 0 
etcd_worker_nodes  = 0
cp_only_nodes      = 1  # control plane only node count
cp_worker_nodes    = 0
# Numbers 1-6 correspond to: all-roles (1), etcd-only (2), etcd-cp (3), etcd-worker (4), cp-only (5), cp-worker (6).
role_order         = "2,5"
```

The role_order determines the order of nodes in the server ip array that will get returned in the factory cluster object. 
server1 -> etcd only
server2 -> control plane only
agent1 ->  agent/worker node

Note/TODO: k3s external db fails working with etcd only node. Refer: https://docs.k3s.io/datastore/ha

## Validating Secrets-Encryption

For patch validation test runs, we need a split role setup for this test:
1 Etcd ONLY node
2 Control Plane ONLY node
1 Agent node

To set this up, please use the following in the tfvars file: 

```
no_of_server_nodes = 0  # This is for all roles server - etcd + control plane
no_of_worker_nodes = 1  # Agent node
split_roles        = true
etcd_only_nodes    = 1  # etcd only node count
etcd_cp_nodes      = 0 
etcd_worker_nodes  = 0
cp_only_nodes      = 2  # control plane only node count
cp_worker_nodes    = 0
# Numbers 1-6 correspond to: all-roles (1), etcd-only (2), etcd-cp (3), etcd-worker (4), cp-only (5), cp-worker (6).
role_order         = "2,5"
```
Please note, we can also run this test on a regular HA setup - 3 all-roles server, 1 worker node. (without split roles)

Please set the server_flags in .tfvars file for k3s:
```
server_flags   = "secrets-encryption: true\n"
```

The test tag `secretsEncryptMethod` is optional which is set to `both` by default, which performs both `prepare/rotate/reencrypt` and `rotate-keys` operations. Other values that is accepted are `classic`, which performs `prepare/rotate/reencrypt` operations and `rotate-keys` which performs only `rotate-keys` operations.
Additionally starting v1.30.12 and above, support for secretbox has been added only for `rotate-keys` and below can be added on the `server_flags` to test that feature.
```
secrets-encryption-provider: secretbox
```

Note/TODO: k3s external db fails working with etcd only node. Refer: https://docs.k3s.io/datastore/ha

## Validating Dual-Stack

- Required vars for `.env` file

```
TEST_DIR=dualstack
```

- Required vars for `*.tfvars` file
- `kubelet-arg: \n - node-ip=0.0.0.0` is required to be added to both server and worker flags if the public and private IPv6 IPs are same

```
enable_public_ip     = true
enable_ipv6          = true
server_flags         = "cluster-cidr: <ipv4-cluster-cidr>,<ipv6-cluster-cider>\nservice-cidr: <ipv4-service-cidr>,<ipv6-service-cidr>\nkubelet-arg: \n - node-ip=0.0.0.0\n"
worker_flags         = "\nkubelet-arg: \n - node-ip=0.0.0.0\n"
no_of_bastion_nodes  = 1
bastion_subnets      = "<dual-stack-subnet>"
```
- Test package should be `dualstack`
- AWS config (sg, vpc) is available only in US-WEST-1 region
- Split roles is not supported at this time (Future enhancement)
- Reorder IP is not supported at this time (Future enhancement)

## Validating IPv6 Only

- Required vars for `.env` file

```
ENV_MODULE=ipv6only
TEST_DIR=ipv6only
```

- Required vars for `*.tfvars` file

```
enable_public_ip     = false
enable_ipv6          = true
server_flags         = "cluster-cidr: <ipv6-cluster-cider>\nservice-cidr: <ipv6-service-cidr>"
worker_flags         = ""
no_of_bastion_nodes  = 1
bastion_subnets      = "<dual-stack-subnet>"
```
- Test package should be `ipv6only`
- AWS config (sg, vpc) is available only in US-WEST-1 region
- Split roles is not supported at this time (Future enhancement)
- RPM install is not supported at this time (Future enhancement)

## Validating Rancher Deployment

- Required flags in `*.tfvars` file
```
create_lb: true
```

#### For executing locally via docker
- Optional flags that can be added in `.env` file. Default values are set on `entrypoint/deployrancher/rancher_suite_test.go`
```
CERT_MANAGER_VERSION=v1.16.1
CHARTS_VERSION=v2.7.12
CHARTS_REPO_NAME=<charts repo name>
CHARTS_REPO_URL=<charts repo url>
CHARTS_ARGS=bootstrapPassword=admin,replicas=1 #(Comma separated chart args)
```

#### For executing in Jenkins or locally without docker
- Optional flags that can be passed as test parameters. Default values are set on `entrypoint/deployrancher/rancher_suite_test.go`
```
go test -timeout=30m -v -tags=deployrancher ./entrypoint/deployrancher/... \
-certManagerVersion v1.13.3 \
-chartsVersion v2.7.12 \
-chartsRepoName <charts repo name> \
-chartsRepoUrl <charts repo url> \
-chartsArgs bootstrapPassword=admin,replicas=1
```

#### For Rancher v2.7.12, need to add these additional charts args
```
chartsArgs rancherImage=<image or url>,extraEnv[0].name=CATTLE_AGENT_IMAGE,extraEnv[0].value=<image or url>-agent:v2.7.12
```

## Validating Rancher Day-1 Operations

`entrypoint/rancherday1` tests one k3s/RKE2 RC end to end. `INSTALL_VERSION` is that RC (the version under test), for example `v1.35.11-rc1+rke2r1`. On the same product (`ENV_PRODUCT`) the suite:

1. creates the host cluster on `INSTALL_VERSION`, with `SERVER_FLAGS`/`WORKER_FLAGS`, and deploys cert-manager and Rancher on it, like `deployrancher`; then reboots every host node at once (each must come back with a new boot id) and waits for Ready nodes, the `rancher` and `rancher-webhook` rollouts and the API;
2. points Rancher's `rke-metadata-config` at the data.json under test and waits for `INSTALL_VERSION` in `/v1-<product>-release/releases`;
3. screenshots the create-cluster **Kubernetes Version** dropdown, which must list `INSTALL_VERSION`; on rke2 it also screenshots the **Container Network** dropdown, which must list the provision CNI;
4. provisions a custom cluster on `INSTALL_VERSION` with the `provisionNodes` layout;
5. takes an etcd snapshot of it, deletes a marker ConfigMap, restores the snapshot and checks the marker is back;
6. installs the version's `K8S_PREVIOUS_VERSIONS` entry (a released, older version) as a standalone cluster with the `importNodes` layout and imports it;
7. screenshots the imported cluster's edit dropdown, which must list `INSTALL_VERSION`, then upgrades it to `INSTALL_VERSION` through Rancher's imported-cluster version management.

`K8S_VERSION` / `-k8sVersion` is optional. It defaults to `INSTALL_VERSION`, and the suite rejects any other value. The dashboard hides older patches of a minor version, so the create dropdown is only expected to list one patch per minor.

#### Several versions in one run

Rancher is deployed once, on `INSTALL_VERSION`. Steps 3–7 (dropdowns, provision, snapshot/restore, import, upgrade) can run on several versions of the product, typically one per Kubernetes branch the Rancher line supports (for 2.16: 1.37, 1.36 and 1.35):

```
INSTALL_VERSION=v1.37.3+k3s1
VERSIONS=v1.37.3+k3s1,v1.36.7+k3s1,v1.35.11+k3s1
K8S_PREVIOUS_VERSIONS=v1.37.2+k3s1,v1.36.6+k3s1,v1.35.10+k3s1   # import starting points, by position
QASE_RUN_IDS=1168,1167,1166                                       # one Qase run per version, by position
```

- `VERSIONS` is required. It usually includes `INSTALL_VERSION`, but it doesn't have to: a new minor's RC (e.g. `v1.38.0-rc3+k3s1`) is tested on a host still on the previous released minor (`INSTALL_VERSION=v1.37.4+k3s1`), because the new Rancher can't run on the new minor yet. The one-time Qase cases (install and reboot, KDM) then go to the first version's run. When you bump `INSTALL_VERSION` to an RC that is under test, update `VERSIONS` too. A single version is a one-entry list (`VERSIONS=v1.37.3+k3s1`, `K8S_PREVIOUS_VERSIONS=v1.37.2+k3s1`). These replace `K8S_PREVIOUS_VERSION`/`-k8sPreviousVersion`, which the suite no longer reads; rename it in a local `config/.env`. With one version the clusters keep their names, `day1-custom` and `day1-import`; with several they are named by minor, e.g. `day1-custom-1-36`.
- Every list entry is checked before any infrastructure: lengths match, one version per minor, every version and previous release is in the KDM data, each previous release is older than its version, and the release-artifact checks run for all versions. `QASE_RUN_IDS` turns Qase reporting on (empty: off; `REPORT_TO_QASE` and `QASE_RUN_ID` are not read by this suite); each run must contain the cases it receives.
- Each step has one spec per version, e.g. `Provisions a custom cluster for v1.36.7+k3s1`. The first version's spec starts the step for every version (EC2 nodes are created, registered and installed in parallel), and the later specs wait for their own cluster, so the versions progress side by side in Rancher. A version that fails to start fails only its own specs.
- Qase: each version's per-version cases go to its own run; the one-time cases (install and reboot, KDM) go to the run of the version that equals `INSTALL_VERSION` (else the first).
- Every version gets the full `provisionNodes` and `importNodes` layouts, so the node count multiplies (defaults: 10 nodes per version, plus the host). Raise `TIMEOUT` for three versions (about 1h10m–1h30m of day-1 work after the deployment).

Node layouts are comma-separated `roles:count` groups. Roles are `etcd`, `controlplane` (or `cp`) and `worker`, joined with `+`. A layout holds at most 10 nodes.

| Flag (env) | Default | Example |
|---|---|---|
| `-provisionNodes` (`PROVISION_NODES`) | `etcd:3,controlplane:2,worker:1` | `etcd+cp+worker:3` (3 all-role nodes) |
| `-importNodes` (`IMPORT_NODES`) | `etcd+controlplane:3,worker:1` | `etcd+cp:1` (single server) |

- `provisionNodes` must include at least one etcd, one controlplane and one worker node.
- `importNodes` must start with `etcd+controlplane` servers and may add `worker` agents. The first server starts with `cluster-init`; the other servers and agents join it over its private IP.
- The join token is written to `/etc/rancher/<product>/config.yaml` over SSH stdin, so it never appears on a command line.

The downstream clusters' CNI and the standalone cluster's hardening are separate from the host cluster's `SERVER_FLAGS`. These options are **rke2-only**: the suite rejects them for k3s, so k3s clusters always use their defaults.

| Flag (env) | Default | Applies to |
|---|---|---|
| `-provisionCni` (`PROVISION_CNI`) | empty: KDM's default for `INSTALL_VERSION` (calico), which the dashboard preselects | provisioned custom cluster, always set as `rkeConfig.machineGlobalConfig.cni` |
| `-importCni` (`IMPORT_CNI`) | empty: the `cni` in `-importServerFlags`, else rke2's default (canal) | standalone servers' `config.yaml` `cni:` |
| `-importServerFlags` (`IMPORT_SERVER_FLAGS`) | empty | extra `config.yaml` lines for standalone servers, `\n`-separated like createcluster `server_flags` |
| `-importWorkerFlags` (`IMPORT_WORKER_FLAGS`) | empty | extra `config.yaml` lines for standalone agents |
| `-importOptionalFiles` (`IMPORT_OPTIONAL_FILES`) | empty | space-separated `dest,url[,sha256]` files fetched on standalone servers before rke2 starts (`https` only) |

To import a hardened standalone cluster into Rancher on a hardened rke2 host, pass the createcluster job's CIS options:
```
-importServerFlags "profile: cis\npod-security-admission-config-file: /etc/rancher/rke2/custom-psa.yaml"
-importWorkerFlags "profile: cis"
-importOptionalFiles "/etc/rancher/rke2/custom-psa.yaml,https://gist.githubusercontent.com/rancher-max/e1c728805b1e5aae8b547b075261bb56/raw/f4fb18e53d458d093a6b3dfe113649fc7e0dea5d/pod_security_config.yaml"
```
On a node whose flags set `profile: cis`, the suite first creates the `etcd` user and writes the CIS sysctls to `/etc/sysctl.d/60-rke2-cis.conf`, like the qa-infra playbook. The flags may not set `server`, `token`, or `cluster-init`, which the suite writes itself. They may not set `cni` when `-importCni` is given. These conflicts are rejected before any infrastructure is created.

Both CNIs must be among the KDM `serverArgs.cni` options for their version (the `VERSIONS` entry or its `K8S_PREVIOUS_VERSIONS` entry); this is also checked before any infrastructure is created. Once a cluster is ready, the suite checks that its `kube-system` HelmCharts deploy exactly that CNI (`rke2-<name>` per name, e.g. `rke2-multus` and `rke2-canal`). It checks the custom cluster after provisioning, and the imported cluster after the import and again after the Rancher upgrade.

Once each downstream cluster is up, the suite logs the `/etc/rancher/<product>/config.yaml` and `config.yaml.d/*.yaml` of every node it created, at debug level (`LOG_LEVEL=debug`). Values of keys containing `token`, `secret`, `password`, `access-key`, or `datastore-endpoint` are shown as `<redacted>`.

Steps run with `ContinueOnFailure`: the import and its upgrade still run when a custom-cluster step fails, and steps whose prerequisite failed are skipped.

- `kdmSource` takes a raw data.json `https` URL or a `rancher/kontainer-driver-metadata` PR URL, which is pinned to the PR head commit. A PR must target the KDM branch of the Rancher chart's line (`chartsVersion` 2.16.x needs `dev-v2.16` or `release-v2.16`); this is checked before any infrastructure is created. A raw URL skips that check, and its spec is skipped.
- Each `K8S_PREVIOUS_VERSIONS` entry must be older than its `VERSIONS` entry (major.minor.patch), so the imported cluster's upgrade is never a downgrade.
- Every `VERSIONS` and `K8S_PREVIOUS_VERSIONS` entry must be listed in that data.json for the product. This is checked before any infrastructure is created.
- Downstream nodes are extra EC2 instances (10 with the default layouts) that use the cluster's AMI, instance type, subnet, security group and SSH key. Each ID is written to the qainfra run's `extra-instances.txt` as soon as it's created. With `-destroy true`, cleanup happens in two places:
  - the suite's AfterSuite terminates them in parallel and waits until each is gone, before the infrastructure is destroyed;
  - the run's `destroy.sh` terminates whatever is still listed in `extra-instances.txt` before `tofu destroy`. The Jenkinsfile's `finally` step always runs `destroy.sh`, so this covers aborted builds, killed or timed-out test processes, and crashed containers.

  `destroy.sh` targets the run's own region (saved in `run.json` when tofu applies), not `AWS_REGION`. It checks `extra-instances.txt` even when the run is already marked destroyed. The suite's Go cleanup leaves the run marked `destroying` while any listed instance remains, and `destroy.sh` empties the list once every instance is confirmed gone.

  An instance that can't be terminated fails `destroy.sh` after `tofu destroy` has still run, so the build fails and the run's state is kept for a retry (`FORCE=1 sh destroy.sh`). With `-destroy false`, nothing is terminated, and the instance IDs are logged and listed in `rancher-access.txt`. Every suite that creates nodes through the AWS SDK gets this, including cluster restore and node replacement. The nodes are named `<RESOURCE_NAME>-day1-*-distros-qa`.
- `-provisionType nodedriver` (`PROVISION_TYPE`; default `custom`) has Rancher create the provisioned cluster's nodes with its Amazon EC2 node driver instead of registering nodes the suite launches. The cluster is named `<HOSTNAME_PREFIX>-<short version>-<product>-prov`, e.g. `agr1372-1374rc4-rke2-prov` for `v1.37.4-rc4+rke2r1`, instead of `day1-custom-1-37`. Each `provisionNodes` group is one machine pool, `pool1`, `pool2`, ...: `etcd:3,cp:2,worker:1` makes 3 pools, `etcd+cp:3,worker:1` makes 2. Rancher names each machine, and its EC2 instance, `<cluster>-<pool>-<suffix>`, e.g. `agr1372-1374rc4-rke2-prov-pool1-x7k2p-9qzrt`. Details:
  - The machines use the TFVARS AMI, instance type, VPC, subnet, zone, volume and SSH user, and the security group by name, which the driver never modifies. The import workflow is unchanged.
  - The suite creates a Rancher cloud credential from `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY` (both required) and leaves it in Rancher; it goes away with the host cluster.
  - Rancher creates its own SSH keys, so the suite reaches the cluster through a Rancher-generated kubeconfig, written 0600 to a temporary directory outside the artifacts and removed at cleanup. Node journals and configs aren't collected for these nodes.
  - Every instance is tagged `dtf-run=<qainfra run ID>` and `Team=distros-qa`. The suite adds the tagged instances to `extra-instances.txt` after each provisioning wait and at cleanup. With `-destroy true`, cleanup deletes the node-driver clusters in Rancher (up to 10 minutes), then terminates whatever is still tagged. In runs that used the node driver, `destroy.sh` also terminates every live instance with the run's tag, after `tofu destroy` and on a rerun of a destroyed run, so an aborted build can't leak them.
  - The create dropdown screenshot still comes from the custom create page; both pages list the same KDM versions.
- Needs Chromium or Chrome and a connected environment, because Rancher downloads data.json and the nodes download install scripts. Air-gap is not supported.
- Chromium, skopeo, gnupg and xmllint (for the release checks) are installed only for this suite, so other jobs keep their image size. `Dockerfile.jenkins` and `Dockerfile.build` take `--build-arg CHROMIUM=true`; `scripts/build.sh` passes it when `TEST_DIRECTORY=rancherday1` (Jenkins), and `scripts/docker_run.sh` when `TEST_DIR=rancherday1` (local). The Jenkinsfile is unchanged.
- Jenkins: set `TIMEOUT` to at least `240m`, and keep `RESOURCE_NAME` to 9 characters or fewer, because qainfra caps the hostname prefix built from it.

Artifacts are written to `artifacts/rancherday1/`. Jenkins archives them as build artifacts, except `rancher-access.txt`, which holds the admin password: Jenkins deletes it instead of archiving it. On Jenkins, the admin password is therefore the job's `bootstrapPassword` chart arg, or, if that's unset, Rancher's `bootstrap-secret`.
- `screenshots/NN-*.png`: the dropdowns, plus every cluster after each successful operation.
- `kdm-evidence.md`: when every spec that ran passed, a comment to paste into the KDM issue: product, Rancher version, versions tested (and the imported clusters' previous versions), the data.json URL and KDM PR branch, the tests performed, and under each section (Check KDM, Provisioning and snapshots, Import and Upgrade, final cluster list after the reboot) the screenshot files to drag in with the check each one proves. Any failed spec replaces the comment with a "do not post" list of the failures. Both end with a table of every evidence screenshot, its spec and its result. Nothing is posted to GitHub automatically.
- `kdm-evidence-short.md`: the same pass/fail gate, header (KDM source, Rancher and versions tested) and list of tests performed, but only three screenshot sections: the create-cluster dropdowns, the imported clusters' upgrade dropdowns, and `NN-final-cluster-list-before-reboot.png`. Its table lists only those screenshots.
- `debug/NN/`: written per failed spec. It holds:
  - `spec.txt`: the failure message;
  - from the Rancher host cluster:
    - the Rancher and `rancher-webhook` logs;
    - provisioning/management clusters, control planes, machines (wide and YAML) and etcd snapshots;
    - `fleet-default` events, `cattle-system` pods and the host cluster's nodes;
    - the key settings: server URL and version, KDM URL, default versions, version management;
  - from each downstream cluster (`custom-*`/`import-*`): its nodes, all pods, cluster-agent logs, and the system-upgrade-controller plans, jobs and log used by imported upgrades;
  - per downstream node, `<node>-system-agent-journal.log` (the last 2000 lines of `rancher-system-agent`, which runs Rancher's plans such as `k3s etcd-snapshot save`) and `<node>-<product>-journal.log`; `<node>-<product>-config.txt` (its config files, redacted as above); custom nodes also get `<node>-system-agent-path.txt`, which shows the agent's process and env-file `PATH`, whether `/usr/local` is a separate mount, and where the k3s/rke2 binary really is;
  - the browser console.

The job log also records every command the workflow runs and its output (tail): settings changes, cluster manifests, node registration, standalone installs, the import, the snapshot/restore/upgrade patches, and the marker ConfigMap checks. Registration and join tokens are always shown as `<token>`/`<join-token>`. Long waits log the observed state (ready flag, Rancher version, each node's version, snapshot/restore phase) whenever it changes. When Rancher marks a snapshot or restore `Failed`, the spec fails at once, because a new request is needed to retry. The failure message then quotes the custom nodes' `rancher-system-agent` errors from the last hour.
- `screenshots/NN-FAILED-<spec>-page.png` and `NN-FAILED-<spec>-clusters.png`, per failed spec. The first is the page the browser was on; it explains UI failures, but for API-driven steps it's whatever an earlier UI step left open. The second is a fresh Cluster Management list showing every cluster's state and version at the time of the failure.

Qase: with `QASE_RUN_IDS` set, the suite reports one result per case into each version's run instead of one for `QASE_TEST_CASE_ID`. Each result carries its specs' screenshots as Qase attachments, including the `FAILED-*` page and cluster-list screenshots of a failed spec; a file that fails to upload is logged and left out. A case passes only when all of its specs pass. It fails when any of them fails, and it's `blocked` when none failed but some were skipped or never ran (a prerequisite failed). The mapping is `qaseCaseSets` in `rancherday1_suite_test.go`:

| Case | Specs |
|---|---|
| 171 Install on a Cluster | host cluster build, node and pod checks, cert-manager, Rancher deploy and connect, host reboot |
| 195 KDM PRs against their branches | KDM PR branch check, KDM load |
| 173 | create dropdown, custom cluster provisioning |
| 176 | etcd snapshot, restore |
| 169 | import, imported edit dropdown, upgrade |

With `-qaseCaseSet postrelease` (the post-release jobs), only two cases are reported:

| Case | Specs |
|---|---|
| 281 Rancher Prime: Install on a Cluster (Post-release) | host cluster build, node and pod checks, cert-manager, Rancher deploy and connect, host reboot |
| 216 | KDM load, create dropdown, custom cluster provisioning, etcd snapshot and restore |

A case that uses a deselected workflow's specs isn't reported, because it never ran.

Credentials: the browser authenticates with an API session token set as an `httpOnly` cookie, so no password is typed or rendered. A screenshot is refused when the page shows the bootstrap password, the session token or a registration token. Registration and import commands are sent over SSH stdin, so their tokens never appear in logs or errors.

Every suite flag can also be set in `config/.env`; a flag given on the command line wins. The host cluster is installed by qainfra, so its RC must be available in `INSTALL_CHANNEL`. Use `INSTALL_CHANNEL=testing` for RCs, because RC rpms (`INSTALL_METHOD=rpm`) exist only there.

| `config/.env` | Flag | Purpose |
|---|---|---|
| `INSTALL_VERSION`, `INSTALL_CHANNEL` | n/a (cluster config) | RC under test: host cluster, custom cluster and imported upgrade target |
| `SERVER_FLAGS`, `WORKER_FLAGS`, `OPTIONAL_FILES`, `INSTALL_METHOD` | n/a (cluster config) | host cluster install. rke2 `profile: cis` needs the PSA file in `OPTIONAL_FILES` and `pod-security-admission-config-file` in `SERVER_FLAGS` |
| `CHARTS_VERSION`, `CHARTS_REPO_NAME`, `CHARTS_REPO_URL`, `CHARTS_ARGS` | `-chartsVersion` … | Rancher chart to install |
| `CERT_MANAGER_VERSION` | `-certManagerVersion` | cert-manager version |
| `KDM_SOURCE` | `-kdmSource` | KDM PR URL (pinned to its head commit), raw data.json URL, or a GitHub file page such as `https://github.com/rancher/kontainer-driver-metadata/blob/dev-v2.16/data/data.json` (read through its raw URL). Only a PR gets the KDM branch check |
| `K8S_VERSION` | `-k8sVersion` | optional; defaults to, and must equal, `INSTALL_VERSION` |
| `VERSIONS` | `-versions` | required: comma-separated versions the provision and import workflows run on, one per minor; usually including `INSTALL_VERSION`, but not required (see above) |
| `K8S_PREVIOUS_VERSIONS` | `-k8sPreviousVersions` | comma-separated released versions the imported clusters start on, one per entry of `VERSIONS`; required with `RUN_IMPORT=true` |
| `QASE_RUN_IDS` | `-qaseRunIds` | comma-separated Qase run numbers, one per entry of `VERSIONS`; empty means no Qase reporting |
| `PROVISION_NODES`, `IMPORT_NODES` | `-provisionNodes`, `-importNodes` | node layouts |
| `PROVISION_CNI`, `IMPORT_CNI` | `-provisionCni`, `-importCni` | rke2 downstream CNI; see defaults above |
| `IMPORT_SERVER_FLAGS`, `IMPORT_WORKER_FLAGS`, `IMPORT_OPTIONAL_FILES` | `-importServerFlags` … | rke2 standalone `config.yaml` lines and files, e.g. CIS hardening |
| `DESTROY` | `-destroy` | keep or tear down all infrastructure |
| `RANCHER_FORCE_PASSWORD_CHANGE` | `-rancherForcePasswordChange` | default `true`; see below |
| `RUN_PROVISION`, `RUN_IMPORT` | `-runProvision`, `-runImport` | default `true`; select the provision (create dropdown, custom cluster) and import+upgrade workflows. A deselected workflow's specs skip, and its inputs aren't required (`K8S_PREVIOUS_VERSIONS` is needed only with `RUN_IMPORT=true`) |
| `PROVISION_TYPE` | `-provisionType` | `custom` (default): the suite launches EC2 nodes and registers them; `nodedriver`: Rancher creates them in machine pools (see above) |
| `RUN_SNAPSHOT` | `-runSnapshot` | default `true`; takes an etcd snapshot of the provisioned custom cluster and restores it (needs `RUN_PROVISION`). `false` skips only those two specs: the case set is reported on the specs that ran, so post-release case 216 covers KDM load, the create dropdown and provisioning, and RC case 176 (snapshot/restore only) isn't reported. The GA post-release jobs default it to `false` |
| `RUN_REBOOT` | `-runReboot` | default `true`; runs last: waits until Rancher's charts are deployed with no `helm-operation` running for 3 minutes (a reboot mid-upgrade leaves a release `pending-upgrade`, which Rancher never retries). A release already stuck `pending-*` for 5 minutes with no `helm-operation` running, e.g. fleet left `pending-install` when a Rancher pod restarted during startup, is logged as a `Rancher finding` warning and ignored before and after the reboot; a release that gets stuck after the reboot still fails the step. It then reboots every host cluster node, then checks the nodes, Rancher, its webhook and charts, and the custom and imported clusters come back. It screenshots the cluster list before (`NN-final-cluster-list-before-reboot.png`) and after (`NN-rancher-after-host-reboot.png`), each once `local` and every day-1 cluster that was Ready shows Active. After the reboot they must stay Active for 3 minutes, since the restarted controllers can show Active before marking a cluster Unavailable while its agent reconnects. Each shot is kept only if the clusters are still Active right after it; otherwise it is retaken (up to 3 tries). `false` skips the step; Qase install case 171 (rc) / 281 (postrelease) includes it, so that case is then not reported |
| `RELEASE_CHECKS` | `-releaseChecks` | default `true`; runs [`scripts/release_checks.sh`](release-checks.md) `-v <INSTALL_VERSION>` before any infrastructure is created and stops the run if a build is missing (GitHub assets, Docker Hub images, and `rke2-runtime`, `system-agent-installer-*` and `*-upgrade` in the Prime registry). For rke2 hosts that install from RPMs (RHEL family, SLES 16, or `INSTALL_METHOD=rpm`), it also verifies the signed RPM repository the installer reads for `NODE_OS`/`ARCH` and the rke2 RPMs in it (`RPM_TARGETS`). `false` skips it |
| `PRIME_RC_REGISTRY` | (env only) | `docker://<host>/<namespace>` of the private registry an RC is checked in; required for an RC with `RELEASE_CHECKS=true`, set in the private job definition. The Jenkinsfile forwards it when set. A GA version (post-release) is checked in `registry.rancher.com` |
| `QASE_CASE_SET` | `-qaseCaseSet` | `rc` (default) or `postrelease`; which Qase cases are reported to `QASE_RUN_IDS` |

With `DESTROY=false` the run leaves Rancher up for manual checks. It revokes its own API token, sets the admin account to "must change password", and writes `artifacts/rancherday1/rancher-access.txt` (mode 0600). That file holds the Rancher URL, the admin login and the kept downstream EC2 instance IDs; logs show only its path. Your first UI login with that password makes you choose a new one. Leave the chart's `bootstrapPassword` unset to get a random admin password.

#### For executing locally via docker
Example `config/.env` lines for rke2, Rancher 2.14, with the same host-cluster settings as the `rke2_rancher_day1_qainfra` Jenkins job. Quote values with spaces, because `scripts/docker_run.sh` sources this file:
```
ENV_PRODUCT=rke2
INSTALL_VERSION=v1.35.11-rc1+rke2r1
INSTALL_MODE=INSTALL_RKE2_VERSION
INSTALL_CHANNEL=testing
INSTALL_METHOD=rpm
SERVER_FLAGS="profile: cis\nselinux: true\npod-security-admission-config-file: /etc/rancher/rke2/custom-psa.yaml\ncni: cilium\n"
WORKER_FLAGS="profile: cis\nselinux: true\n"
OPTIONAL_FILES=/etc/rancher/rke2/custom-psa.yaml,https://gist.githubusercontent.com/rancher-max/e1c728805b1e5aae8b547b075261bb56/raw/f4fb18e53d458d093a6b3dfe113649fc7e0dea5d/pod_security_config.yaml
CHARTS_VERSION=2.14.8-5739c20-head
CHARTS_REPO_NAME=optimus
CHARTS_REPO_URL=https://charts.optimus.rancher.io/server-charts/latest
CHARTS_ARGS=bootstrapPassword=admin,rancherImage=<registry-host>/rancher/rancher
CERT_MANAGER_VERSION=v1.21.3
KDM_SOURCE=https://github.com/rancher/kontainer-driver-metadata/pull/2249
VERSIONS=v1.35.11-rc1+rke2r1
K8S_PREVIOUS_VERSIONS=v1.35.10+rke2r1
```

#### For executing in Jenkins or locally without docker
```
# INSTALL_VERSION=v1.37.3-rc1+k3s1 (the RC under test) comes from config/.env
go test -timeout=240m -v -count=1 ./entrypoint/rancherday1/... \
-chartsVersion 2.16.0-7c25ce9-head \
-chartsRepoName optimus \
-chartsRepoUrl https://charts.optimus.rancher.io/server-charts/latest \
-kdmSource https://github.com/rancher/kontainer-driver-metadata/pull/2248 \
-versions v1.37.3-rc1+k3s1 \
-k8sPreviousVersions v1.37.2+k3s1 \
-destroy true
```

Sample map (charts repo `https://charts.optimus.rancher.io/server-charts/latest`). Each KDM PR carries the RCs of one product only:

| Rancher (`chartsVersion`) | Product | `kdmSource` PR | `INSTALL_VERSION` (RC) | `k8sPreviousVersions` |
|---|---|---|---|---|
| 2.16.0-7c25ce9-head | k3s | rancher/kontainer-driver-metadata#2248 | v1.37.3-rc1+k3s1 | v1.37.2+k3s1 |
| 2.15.4-ce34ff1-head | k3s | rancher/kontainer-driver-metadata#2247 | v1.36.7-rc1+k3s1 | v1.36.6+k3s1 |
| 2.14.8-5739c20-head | k3s | rancher/kontainer-driver-metadata#2246 | v1.35.11-rc1+k3s1 | v1.35.10+k3s1 |
| 2.16.0-7c25ce9-head | rke2 | rancher/kontainer-driver-metadata#2251 | v1.37.3-rc1+rke2r1 | v1.37.2+rke2r1 |
| 2.15.4-ce34ff1-head | rke2 | rancher/kontainer-driver-metadata#2250 | v1.36.7-rc1+rke2r1 | v1.36.6+rke2r2 |
| 2.14.8-5739c20-head | rke2 | rancher/kontainer-driver-metadata#2249 | v1.35.11-rc1+rke2r1 | v1.35.10+rke2r1 |

## Validating with kubeconfig file

- Please note that you also need to update on the `*.tfvars` the var `aws_user` with the correct one that was used to create the cluster.
- Required variables in `.env` file
```
KUBE_CONFIG=<kubeconfig file base64-encoded>
BASTION_IP=<bastion public ip> when testing Dual-Stack
```

## Validating Reboot Instances

- Required vars in `*.tfvars` file:
```
 create_eip =   true
```
- Optional vars for in `.env` file: Will be to not release EIPs after the test, so you can reuse the kubeconfig file.
Please note that using this option set to `false` you will need to manually release the EIPs.
 ```
 RELEASE_EIP=false
 ```

## Validating Airgap Cluster 

### Using Private Registry

- Required vars in `*.tfvars` file:
```
enable_public_ip     = false
enable_ipv6          = false
no_of_bastion_nodes  = 1
bastion_subnets      = "<ipv4-subnet>"
```
#### For local/docker

- Required vars in `.env` file: `ENV_MODULE` stores the terraform module dir under /modules that will be used to create the airgapped clusters

```
ENV_MODULE=airgap
TEST_DIR=airgap
TEST_TAG=privateregistry
```
- Optional vars in `.env` file: `IMAGE_REGISTRY_URL`, `REGISTRY_USERNAME` and `REGISTRY_PASSWORD` can be user configured, default will be used if not provided
```
IMAGE_REGISTRY_URL=registry_url
REGISTRY_USERNAME=testuser
REGISTRY_PASSWORD=testpass432
```

#### For Jenkins

- `MODULE` **should** be `airgap`
- `TEST_DIR` **should** be `airgap`
- `TEST_TAGS` **should** include `-tags=privateregistry` and **as optional** may include `-registryUsername testuser -registryPassword testpass432 -imageRegistryUrl registry_url`

### Using System Default Registry

- Required vars in `*.tfvars` file:
```
enable_public_ip     = false
enable_ipv6          = false
no_of_bastion_nodes  = 1
bastion_subnets      = "<ipv4-subnet>"
```
#### For local/docker

- Required vars in `.env` file: `ENV_MODULE` stores the terraform module dir under /modules that will be used to create the airgapped clusters

```
ENV_MODULE=airgap
TEST_DIR=airgap
TEST_TAG=systemdefaultregistry
```
- Optional vars in `.env` file: `IMAGE_REGISTRY_URL`, `REGISTRY_USERNAME` and `REGISTRY_PASSWORD` can be user configured, default will be used if not provided
```
IMAGE_REGISTRY_URL=registry_url
REGISTRY_USERNAME=testuser
REGISTRY_PASSWORD=testpass432
```

#### For Jenkins

- `MODULE` **should be** `airgap`
- `TEST_DIR` **should** be `airgap`
- `TEST_TAGS` **should** include `-tags=systemdefaultregistry` and **as optional**, include `-registryUsername testuser -registryPassword testpass432 -imageRegistryUrl registry_url`

#### With the qainfra provisioner (`PROVISIONER_MODULE=qainfra`)

- The legacy `*.tfvars` keys above (`enable_public_ip`, `no_of_bastion_nodes`, `bastion_subnets`) are **not** used. Set `MODULE=airgap` and a qainfra-format `vars.tfvars`; the framework adds `airgap_setup=true` and `bastion={enabled=true}` for the `cluster_nodes` module and installs the product offline through `ansible/airgap/airgap-playbook.yml` in qa-infra-automation (`QA_INFRA_REF`, resolved once to a commit).
- Registry credentials: by default user `testuser` with a random per-run password for the throwaway bastion registry. To override, set `REGISTRY_USERNAME` / `REGISTRY_PASSWORD` in the environment (optional Jenkins credential `AIRGAP_REGISTRY_CREDENTIALS`); `-registryUsername` / `-registryPassword` in `TEST_ARGS` are rejected on qainfra.
- ARM is supported on qainfra (`ARCH=arm64`, `BASTION_INSTANCE_TYPE=t4g.large`); Windows agents, RPM installs and `profile: cis` / `protect-kernel-defaults` are not yet.
- Local run: `make test-tarball` / `make test-private-registry` / `make test-system-default-registry` with the `.env` above plus `PROVISIONER_MODULE=qainfra`.

### Not supported/implemented currently for airgap:
- RPM installs for rke2
- ExternalDB setup
- Split roles
- ARM Architecture (legacy provisioner only; supported on qainfra)

### Using Tarball

- Required vars in `*.tfvars` file:
```
enable_public_ip     = false
enable_ipv6          = false
no_of_bastion_nodes  = 1
bastion_subnets      = "<ipv4-subnet>"
```
#### For local/docker

- Required vars in `.env` file: `ENV_MODULE` stores the terraform module dir under /modules that will be used to create the airgapped clusters

```
ENV_MODULE=airgap
TEST_DIR=airgap
TEST_TAG=tarball
TARBALL_TYPE=tar.zst
```
Note: `TARBALL_TYPE` can be either `tar.zst` (Recommended for speed) or `tar.gz`

#### For Jenkins

- `MODULE` **should be** `airgap`
- `TEST_DIR` **should** be `airgap`
- `TEST_TAGS` **should** include `-tags=tarball`

#### With the qainfra provisioner (`PROVISIONER_MODULE=qainfra`)

- The legacy `*.tfvars` keys above (`enable_public_ip`, `no_of_bastion_nodes`, `bastion_subnets`) are **not** used. Set `MODULE=airgap` and a qainfra-format `vars.tfvars`; the framework adds `airgap_setup=true` and `bastion={enabled=true}` for the `cluster_nodes` module and installs the product offline through `ansible/airgap/airgap-playbook.yml` in qa-infra-automation (`QA_INFRA_REF`, resolved once to a commit).
- Registry credentials: by default user `testuser` with a random per-run password for the throwaway bastion registry. To override, set `REGISTRY_USERNAME` / `REGISTRY_PASSWORD` in the environment (optional Jenkins credential `AIRGAP_REGISTRY_CREDENTIALS`); `-registryUsername` / `-registryPassword` in `TEST_ARGS` are rejected on qainfra.
- ARM is supported on qainfra (`ARCH=arm64`, `BASTION_INSTANCE_TYPE=t4g.large`); Windows agents, RPM installs and `profile: cis` / `protect-kernel-defaults` are not yet.
- Local run: `make test-tarball` / `make test-private-registry` / `make test-system-default-registry` with the `.env` above plus `PROVISIONER_MODULE=qainfra`.

### Not supported/implemented currently for airgap:
- RPM installs for rke2
- ExternalDB setup
- Split roles
- ARM Architecture (legacy provisioner only; supported on qainfra)

## Validating Cluster Reset Restore Path

For patch validation test runs, we need an HA Setup and a single fresh instance:
3 servers
1 agent
1 fresh instance

- Required vars in `*.tfvars` file:

```
server_flags    = "" (unless using a cni)
worker_flags    = "" (unless using a cni)
```

#### For Local/Docker

- Required vars that should be exported anywhere locally:
```
AWS_ACCESS_KEY_ID=<KEY_ID>
AWS_SECRET_ACCESS_KEY=<KEY>
```
- Optional vars in `.env` file: these can be user configured, default will be used if not provided.
```
S3_BUCKET=distros_qa
S3_FOLDER=snapshots
```

### Not supported/implemented currently for cluster restore:
- Hardened Cluster Setup
- ExternalDB Setup
- Selinux Setup

## Validating Conformance Tests with Sonobuoy
 - Please note that the sonobuoy version has not been updated for a year and the functionality of sonobuoy is degrading with minor versions of k8s.
 - Full conformance tests done for patch validations should be 3 servers 1 agent minimum.
 - You can use the make file command `make test-run-sonobuoy` to run the conformance tests.
 - Additionally you can use `go test -timeout=140m -v -count=1 ./entrypoint/conformance/... --ginkgo.timeout=140m` you must extend the ginkgo timeout in addition to the go test timeout 
 - Required vars in `*.tfvars` file minimum conformance configuration: 
```
no_of_server_nodes = 1
no_of_worker_nodes = 1
```
- sonobuoy's output is becoming unreliable for status checks observe remaining count incorrect at 404.
 	sono status
          PLUGIN     STATUS   RESULT   COUNT                                PROGRESS
             e2e   complete   passed       1   Passed:  0, Failed:  0, Remaining:404
    systemd-logs   complete   passed       2
 Sonobuoy has completed. Use `sonobuoy retrieve` to get results


## Kill all - Uninstall tests
- Based on fixes here https://github.com/rancher/rke2/commit/613399eefdd581b137fc9bd7aeb7fb59ecdfdd8e introduced in v1.30.4 when running kill all script after this,
we are not directly umounting the data dir, which is the behavior tests scripts are expecting.

- Ideally we should run killall uninstall tests on versions above 1.30.4.

- Optionally we can pass `-killallUninstall true` to run kill all-uninstall tests on the end of ValidateCluster tests.

- Despite number of severs/agents those tests are always running only in one server/agent node if any, to avoid unecessary extra time and resources consumption.

## Selinux tests.
These tests are enabled in 3 test suites: 
1. Selinux test suite
2. Validate cluster test suite
3. killall test suite - in particular the uninstall test check only for selinux tests.

When using with the validate cluster test suite: 
- Use the flag `-selinux "${SELINUX_TEST}"` where SELINUX_TEST value is a boolean: `true` or `false`
- `server_flags` should have the value `'selinux: true'` in it
