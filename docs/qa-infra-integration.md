# QA Infrastructure Automation Integration

High level overview of the integration of the `qainfra-automation` repository into the `distros-test-framework` for standardized infrastructure provisioning and product deployment.

## Overview

The supported CI provisioning path uses `qainfra-automation` with OpenTofu and
Ansible. It provides unified K3s and RKE2 configuration and supports additional
infrastructure provider and provisioner implementations.

Promotion is coordinated with Jenkins Job Builder: promote the QA Infra job
definitions validated on JJB staging before or together with this framework
branch. Existing JJB main jobs must not consume this Jenkinsfile beforehand.

### Post-release RPM orchestration

`scripts/Jenkinsfile_post_release_captain` calls the product's
`validate_cluster_rpm_qainfra` and `validate_cluster_arm_rpm_qainfra` jobs for
each `CHANNELS`/`VERSIONS` combination, with at most four children running at
once. It forwards `PROVISIONER_MODULE=qainfra`, the DTF repository/branch and
the managed SSH key name. `QA_INFRA_REF` and `QA_INFRA_REPO` are forwarded only
when nonempty and not the literal `null`; otherwise the child defaults apply.
Each child retains its own OS, architecture, TFVARS and test arguments; the
captain does not enable Prime or replace the child's security configuration.

With `PROPAGATE_CHILD_FAILURES=true`, any child result other than `SUCCESS`
(including `UNSTABLE` or `ABORTED`) marks the captain `FAILURE`; later batches
still run. With `false`, child results do not change the captain's result.
Cancelling or timing out the captain itself stops the remaining batches.

`INSTALL_MODE=auto` selects the release install mode for `PRODUCT_NAME`;
commit installs are not supported by these RPM checks. `DRY_RUN=true` checks
the plan and prints the target jobs without launching builds. Qase reporting
uses the post-release case mapping when explicitly enabled. PEM parameters
are not forwarded; child jobs obtain keys from Jenkins Credentials.

The JJB staging captain must use this QA-infra Jenkinsfile, and all four RPM
child job definitions must declare `QA_INFRA_REPO`. Promote the migration to DTF
`main` before deploying the captain and children's `main` SCM/`BRANCH` defaults.

## Architecture

### Flow Diagram
```
┌─────────────────┐    ┌─────────────────── ┐    ┌─────────────────┐    ┌─────────────────┐
│   Environment   │ -> │   OpenTofu(for now)│ -> │   Node Config   │ -> │   Ansible       │
│     Setup       │    │  Infrastructure    │    │   Extraction    │    │   Deployment    │
│  (entrypoint.sh)│    │   Provisioning     │    │ (buildCluster)  │    │  (K3s/RKE2)     │
└─────────────────┘    └─────────────────── ┘    └─────────────────┘    └─────────────────┘
         │                       │                       │                       │
         v                       v                       v                       v
┌─────────────────┐    ┌──────────────────┐    ┌─────────────────┐    ┌─────────────────┐
│ • .env vars     │    │ Resources:       │    │ • Extract IPs   │    │ • Dynamic       │
│                 │    │ - Instances/VMs  │    │ • Infer roles   │    │   Inventory     │
│ • vars.tfvars   │    │ - DNS records    │    │ • Populate      │    │ • Remote        │
└─────────────────┘    │ - Security Groups│    │   ServerIPs     │    │   Playbooks     │
                       │ - Load Balancer  │    │ • Build cluster │    │                 │
                       └──────────────────┘    │   config        │    │                 │ 
                                               └─────────────────┘    └─────────────────┘
```

## QA Infrastructure Pipeline Flow

The qainfra provisioning pipeline follows these sequential steps:

### Pipeline Steps

1. **Environment Setup**            - Configure variables and container environment
2. **setupDirectories**             - Create temporary directories for Tofu and Ansible
3. **prepareTerraformFiles**        - Copy and configure OpenTofu files
4. **executeInfraProvisioner**      - Provision infrastructure resources
5. **buildClusterConfig**           - Extract node information from Tofu state
6. **setupAnsibleEnvironment**      - Clone remote playbooks and setup inventory
7. **executeAnsiblePlaybook**       - Deploy K3s/RKE2 cluster
8. **addTofuOutputsToConfig**       - Add final outputs to cluster config


### Key Components

- **Remote Repository**: `qa-infra-automation` - Contains Ansible playbooks and scripts
- **Dynamic Inventory**: Uses `cloud.terraform.terraform_provider` plugin
- **Template Substitution**: `envsubst` for environment variable injection
- **Node Roles**: Supports split roles (etcd, cp, worker) and combined roles (inside ansible playbook not distros test framework[for now])

## Configuration

### Environment Variables (.env)

It needs some new environment variables from `config/.env`:

```bash
# FRAMEWORK VARS
PROVISIONER_MODULE=qainfra                                  # Jenkins provisioning path
QA_INFRA_PROVIDER=aws                                       # qainfra module to use: aws, vsphere, harvester, etc. ( for now only aws is supported )
QA_INFRA_REF=main                                           # qa-infra-automation git ref (tag/branch, NOT a bare SHA — feeds `git clone --branch`) for BOTH the tofu module sources and the ansible clone; use it to test an unmerged qa-infra branch end to end
PROVISIONER_TYPE=opentofu                                   # Provisioner type: opentofu(tf), cluster api, etc.
RESOURCE_NAME={your-local-resource-name}                    # Unique resource name prefix for AWS resources (e.g., "mytest123")

# SSH Configuration
SSH_USER=ec2-user                                           # SSH user to connect to instances/vms.
SSH_LOCAL_KEY_PATH="/path/to/private/aws_key.pem"           # Host path to private key

# Product Configuration
NODE_OS=sles15                                              # Node OS to use: sles15, rhel8, rhel9, etc.
CNI=calico                                                  # RKE2 only for now CNI plugin: calico, canal, flannel, etc.
CHANNEL=stable                                              # Channel to use: stable, latest, etc.
ARCH=amd64                                                  # Architecture to use: amd64, arm64, etc.
```

Before stopping or replacing nodes, the AWS cluster-restore and node-replacement
tests read the first server's EC2 `KeyName` using `DescribeInstances`. Additional
nodes reuse that key instead of the independently configured `AWS_SSH_KEY_NAME`.
This works with either provisioning path and does not read OpenTofu state. The
lookup requires one running instance, uses the configured VPC when available,
and requires a VPC for private IPs. A missing/ambiguous instance, missing key, or
API error stops the test before it changes the nodes; there is no fallback to the
configured key. The source node must still be running when this lookup occurs.
The selected key belongs to the AWS client only; SSH settings used for bastion
file names and reports remain unchanged. Clients without this selection keep
using the configured key for instance creation.

### Environment Variables per test

The vars above apply to every run. Each suite (selected by `TEST_DIR`, sometimes refined
by `TEST_TAG`) needs a few extra vars. Uppercase names are canonical; some lowercase
compatibility aliases are still accepted.

```bash
# Common to every suite
ENV_PRODUCT=rke2                                            # rke2 or k3s
INSTALL_VERSION=v1.35.0+rke2r1                              # baseline version to install
INSTALL_CHANNEL=testing                                    # testing | latest | stable
INSTALL_MODE=INSTALL_RKE2_VERSION                          # INSTALL_RKE2_VERSION | INSTALL_RKE2_COMMIT (k3s: INSTALL_K3S_*)
INSTALL_METHOD=                                            # rke2: rpm | tar; blank = installer default (rpm on RHEL/SLES 16, tar elsewhere). Also read from install_method in vars.tfvars
SERVER_FLAGS="write-kubeconfig-mode: 644\nselinux: true"   # \n-separated rke2/k3s config keys
WORKER_FLAGS="selinux: true"
DESTROY=false                                              # true tears the cluster down after the test
TEST_DIR=<suite>                                           # see per-suite below
```

DTF forwards `SERVER_FLAGS` and `WORKER_FLAGS` separately to Ansible. The selected
qa-infra ref must resolve these YAML mappings by node role for RKE2; server flags
are not copied into the global `rke2_additional_config` extra-var. This keeps
server-only settings such as `prime` out of agents and preserves worker overrides.
Role-based selection predates [qa-infra PR #185](https://github.com/rancher/qa-infra-automation/pull/185)
(`d2383fc`); that change fixed compatibility-input precedence, not the introduction
of server/worker selection. Verify the selected ref's behavior rather than treating
that commit as the minimum for role-based flags. Workers need their own hardening
flags. Jenkins warns if these are empty while server flags contain
`profile` or `selinux`; it does not silently copy server-only flags to agents.
Airgap uses its separate provisioning/configuration path.

```bash
# Cluster topology
NO_OF_SERVER_NODES=1                                        # simple mode (all-roles servers + workers)
NO_OF_WORKER_NODES=1
# split roles (set SPLIT_ROLES=true, then counts by role combo)
SPLIT_ROLES=false
ETCD_ONLY_NODES=0
ETCD_CP_NODES=0
ETCD_WORKER_NODES=0
CP_ONLY_NODES=0
CP_WORKER_NODES=0
```

#### Windows agents (RKE2, connected mode only)

Set `NO_OF_WINDOWS_WORKER_NODES` to add Windows workers. A `nodes` entry with `os = "windows"` in `vars.tfvars` is honored only when no node-count env vars are set; Jenkins requires `NO_OF_SERVER_NODES`, so it replaces the `TFVARS` `nodes` list and the count variable is the supported path there. Requirements and behavior:

- Product must be RKE2 and the CNI must be `calico` or `flannel` (set `CNI` or `cni:` in `SERVER_FLAGS`); otherwise provisioning fails before apply.
- Airgap with Windows agents is not supported and is rejected before apply.
- The Windows module arguments are passed to qa-infra only when Windows nodes are requested, so the selected `QA_INFRA_REF` must declare them for Windows runs. Linux-only runs are unaffected.

```bash
NO_OF_WINDOWS_WORKER_NODES=1
AWS_AMI_WINDOWS=<ami-id>
INSTANCE_TYPE_WINDOWS=t3.xlarge        # t3.xlarge or higher
AWS_VOLUME_SIZE_WINDOWS=100            # optional, positive integer
AWS_VOLUME_TYPE_WINDOWS=gp3            # optional
AWS_WINDOWS_SSH_USER=Administrator     # optional
WINDOWS_ENABLE_RDP=false               # optional, true|false; see note below
```

`WINDOWS_ENABLE_RDP=true` has no effect yet. The qa-infra module opens TCP 3389 only when `ssh_allowed_cidrs` is non-empty and returns Administrator passwords only when `private_ssh_key` is set. DTF does not pass either input today.

```bash
# upgradecluster  (TEST_DIR=upgradecluster)
TEST_TAG=upgradesuc                                        # upgradesuc | upgrademanual | upgradereplacement
SUC_UPGRADE_VERSION=v1.36.1+rke2r1                         # upgradesuc
INSTALL_VERSION_OR_COMMIT=v1.36.1+rke2r1                   # upgrademanual / upgradereplacement
CHANNEL=stable
```

```bash
# versionbump  (TEST_DIR=versionbump)
TEST_TAG=components                                        # components | flannel | cilium | calico | canal | multus | versionbump
EXPECTED_VALUE=cilium,cni                                  # comma-sep; count per tag (k3s components=10, rke2 components=7, single-CNI=1-2)
VALUE_UPGRADED=...                                         # same count, post-upgrade (omit to skip the upgrade check)
EXPECTED_CHARTS_VALUE=cilium                               # required non-empty; only asserted for rke2 charts
INSTALL_VERSION_OR_COMMIT=v1.36.1+rke2r1                   # upgrade target
CMD="..."                                                  # only for TEST_TAG=versionbump; must be empty for the other tags
```

```bash
# deployrancher  (TEST_DIR=deployrancher)
CHARTS_REPO_URL=https://releases.rancher.com/server-charts/latest
CHARTS_REPO_NAME=rancher-latest                            # must match the channel in the URL
CHARTS_VERSION=v2.14.0                                     # rancher chart version (helm normalizes the leading v)
CERT_MANAGER_VERSION=v1.19.4                               # must match ^v\d+\.\d+\.\d+$
CHARTS_ARGS=bootstrapPassword=admin                        # comma-separated helm --set args, unquoted
```

```bash
# clusterrestore  (TEST_DIR=clusterrestore)
S3_BUCKET=distrosqa
S3_FOLDER=snapshots
CHANNEL=stable
```

```bash
# conformance  (TEST_DIR=conformance)
SONOBUOY_VERSION=0.57.3                                     # optional

# nvidia  (TEST_DIR=nvidia) — needs a GPU-capable AMI/instance
NVIDIA_VERSION=580.95.05
```

```bash
# airgap  (TEST_DIR=airgap, MODULE=airgap; Linux only on qainfra)
TEST_TAG=tarball                                           # tarball | privateregistry | systemdefaultregistry
TARBALL_TYPE=tar.zst                                       # tarball: tar.zst (fast) | tar.gz
IMAGE_REGISTRY_URL=<REDACTED_PRIME_ARTIFACT_URL>           # optional: Prime artifacts (<base>/<product>/<version>)
REGISTRY_USERNAME=...                                      # both registry methods; optional override of testuser
REGISTRY_PASSWORD=...                                      # random per-run default; never CLI flags or TFVARS
BASTION_INSTANCE_TYPE=t3a.medium                           # optional; same arch as the nodes (t4g.large for arm64)
ARCH=amd64                                                 # amd64 | arm64
# qainfra provisions private nodes + one bastion with cluster_nodes (airgap_setup=true,
# bastion={enabled=true}) and installs the product offline with ansible/airgap/airgap-playbook.yml
# (official install.sh, INSTALL_*_SKIP_DOWNLOAD / INSTALL_RKE2_ARTIFACT_PATH). The suite only
# validates; it does not install. profile: cis / protect-kernel-defaults are rejected for now.
# Every run is identified by QA_INFRA_RUN_ID and keeps tofu state under
# QA_INFRA_STATE_DIR/<run_id>/ with a destroy.sh replaying the apply args. Jenkins keeps that dir
# OUTSIDE the workspace (<agent workspace root>/qainfra-state/<job>/<run_id>), runs destroy.sh in
# `finally` and fails the build if it does not complete; with -destroy false the dir stays for
# manual recovery (`sh destroy.sh` with FORCE=1). The registry credentials file is deleted right
# after the playbook run.
```

Both registry methods require authentication in the QA-infra playbook. Use matching DTF and
QA-infra Airgap revisions: the system-default validator now expects an unauthenticated HTTP 401
with the OS trust store, then verifies an authenticated image pull. It still requires
`system-default-registry` and checks server image prefixes; K3s agents are checked
through their generated containerd sandbox image, without requiring a scheduled pod.
These checks do not rely on source mirrors.

The legacy K3s artifact downloader now rejects an unsupported non-Prime artifact URL
instead of silently ignoring it and falling back to GitHub. Leave the URL empty for
community artifacts.

```bash
# dualstack / ipv6only  (TEST_DIR=dualstack | ipv6only; rke2 or k3s, aws only)
# Needs a qa-infra ref with the dualstack/ipv6 modules (rancher/qa-infra-automation#184,
# plus #266 for k3s) and a dual-stack VPC/subnet/SG in vars.tfvars; optional aws_bastion_subnet (defaults to aws_subnet).
# The suite sets ENV_MODULE (dualstack | ipv6only) itself, and DTF sets enable_ipv6,
# enable_public_ip and no_of_bastion_nodes=1 for the mode. Don't set them yourself.
# SERVER_FLAGS go to etcd/cp nodes and WORKER_FLAGS to agents. Both are parsed as YAML, so
# lists (kubelet-arg) and per-node templates ({{ ansible_host_ipv6 }}) work. Jenkins reads them
# from the server_flags / worker_flags lines in TFVARS.
# Details: docs/qa-infra-internals.md#5-dual-stack-and-ipv6-only-on-qainfra
ENV_PRODUCT=rke2
SSH_USER=ubuntu                                             # must match the AMI's OS user
NODE_OS=ubuntu
SPLIT_ROLES=true
ETCD_ONLY_NODES=1
CP_ONLY_NODES=1
NO_OF_WORKER_NODES=1
```

```bash
# 1. Dual-stack, IPv4 first  (Jenkins job rke2_dual_stack_qainfra)
TEST_DIR=dualstack
SERVER_FLAGS="cni: calico\ningress-controller: traefik\ncluster-cidr: 10.42.0.0/16,2001:cafe:42:0::/56\nservice-cidr: 10.43.0.0/16,2001:cafe:43:0::/112\nkubelet-arg:\n  - node-ip=0.0.0.0"
WORKER_FLAGS="kubelet-arg:\n  - node-ip=0.0.0.0"
# vars.tfvars: dual-stack aws_vpc / aws_subnet / aws_security_group,
#              kube_api_host_ipv6 = false (default)
```

```bash
# 2. Dual-stack, IPv6 first  (Jenkins job rke2_dual_stack_ipv6_qainfra)
TEST_DIR=dualstack
SERVER_FLAGS="cni: calico\ningress-controller: traefik\ncluster-cidr: 2001:cafe:42:0::/56,10.42.0.0/16\nservice-cidr: 2001:cafe:43:0::/112,10.43.0.0/16\nnode-ip: {{ ansible_host_ipv6 }},{{ ansible_default_ipv4.address }}"
WORKER_FLAGS="node-ip: {{ ansible_host_ipv6 }},{{ ansible_default_ipv4.address }}"
# vars.tfvars: dual-stack aws_vpc / aws_subnet / aws_security_group,
#              kube_api_host_ipv6 = true   (nodes join the master over IPv6)
# node-ip uses the node's own IPv4 (ansible_default_ipv4), not ansible_host (the public IPv4).
```

```bash
# 3. IPv6 only  (Jenkins job rke2_ipv6_only_qainfra)
TEST_DIR=ipv6only
SERVER_FLAGS="cni: calico\ningress-controller: traefik\ncluster-cidr: 2001:cafe:42:0::/56\nservice-cidr: 2001:cafe:43:0::/112\ndisable-network-policy: true"
WORKER_FLAGS=                                               # empty: agents get no extra flags
# vars.tfvars: IPv6-only aws_subnet and aws_security_group,
#              aws_bastion_subnet = <a dual-stack subnet> (the bastion needs IPv4 + IPv6)
# Nodes are reached through the bastion; the suite skips its legacy install step and
# runs node/pod checks on the bastion.
```

```bash
# k3s (ENV_PRODUCT=k3s, INSTALL_VERSION=v1.34.2+k3s1); same vars.tfvars as the rke2 cases.
# 4. Dual-stack, IPv4 first (swap both CIDR orders and node-ip for IPv6 first)
TEST_DIR=dualstack
SERVER_FLAGS="cluster-cidr: 10.42.0.0/16,2001:cafe:42::/56\nservice-cidr: 10.43.0.0/16,2001:cafe:43::/112\nflannel-ipv6-masq: true\nnode-ip: {{ ansible_default_ipv4.address }},{{ ansible_host_ipv6 }}"
WORKER_FLAGS="node-ip: {{ ansible_default_ipv4.address }},{{ ansible_host_ipv6 }}"
# 5. IPv6 only
TEST_DIR=ipv6only
SERVER_FLAGS="cluster-cidr: 2001:cafe:42::/56\nservice-cidr: 2001:cafe:43::/112\nflannel-ipv6-masq: true\nnode-ip: {{ ansible_host_ipv6 }}"
WORKER_FLAGS="node-ip: {{ ansible_host_ipv6 }}"
```

Jenkins parameters map onto these vars: `TEST_DIRECTORY` → `TEST_DIR`, `HOSTNAME_PREFIX` →
`RESOURCE_NAME`, and `server_flags`/`worker_flags` in `TFVARS` → `SERVER_FLAGS`/`WORKER_FLAGS`.
The `TFVARS` text is written to `infrastructure/qainfra/vars.tfvars` as-is.

```bash
# External datastore (any suite): set DATASTORE_TYPE=external, else etcd is used
DATASTORE_TYPE=external
EXTERNAL_DB=postgres                                       # postgres | mysql | mariadb | aurora-mysql
EXTERNAL_DB_VERSION=18.3
DB_GROUP_NAME=default.postgres18
EXTERNAL_DB_NODE_TYPE=db.t3.medium
DB_USERNAME=adminuser
DB_PASSWORD=<db-password>
```

```bash
# CIS hardening — qainfra applies the rke2 CIS sysctls + etcd user automatically for any
# node whose server_flags/worker_flags contain "profile: cis":
SERVER_FLAGS="profile: cis\nselinux: true"
WORKER_FLAGS="profile: cis\nselinux: true"

# Rancher on a CIS cluster ALSO needs the custom PSA file delivered and referenced, or
# Rancher's cattle-system pods are rejected by the strict default pod-security:
SERVER_FLAGS="profile: cis\nselinux: true\npod-security-admission-config-file: /etc/rancher/rke2/custom-psa.yaml"
OPTIONAL_FILES=/etc/rancher/rke2/custom-psa.yaml,https://gist.githubusercontent.com/rancher-max/e1c728805b1e5aae8b547b075261bb56/raw/pod_security_config.yaml
```

### Infrastructure Configuration

#### Configuration Files

- `infrastructure/qainfra/vars.tfvars`          - OpenTofu variables (used for both K3s and RKE2)
- `infrastructure/qainfra/ansible/vars.yaml`    - Ansible variables  (used for both K3s and RKE2) ( for easier management inside distros for now it is being handled in code )

#### Key Variables in vars.tfvars

```hcl
user_id             = "distros-qa-"
aws_hostname_prefix  = "distros-qa-"

aws_region          = "<aws-region>"
aws_route53_zone    = "<route53-zone>"
aws_security_group  = ["<security-group-id>"]
aws_vpc             = "<vpc-id>"
aws_volume_size     = "50"
aws_subnet          = "<subnet-id>"
aws_volume_type     = "gp3"
aws_ami             = "<ami-id>"
instance_type       = "t3.xlarge"
aws_ssh_user        = "ec2-user"

public_ssh_key      = "{leave-empty-to-auto-generate}"
aws_access_key      = "{leave-empty-to-use-env-var}"
aws_secret_key      = "{leave-empty-to-use-env-var}"


# Node configuration
nodes = [
  {
    count = 1 
    role  = ["etcd", "cp", "worker"]  # All-in-one master node
  },
  {
    count = 1 
    role  = ["worker"]                # Dedicated worker node
  }
]
```

For `MODULE=airgap` the framework appends the airgap inputs itself (`airgap_setup`,
`bastion_enabled`, `bastion_instance_type`, `run_id`, `qa_infra_sha`, `arch`) and passes them
to the `cluster_nodes` module; do not put `enable_public_ip`/`no_of_bastion_nodes` (legacy
names) in a qainfra tfvars. Nodes get no public IP; every command reaches them through the
bastion (`ProxyCommand`), and the kubeconfig lives on the bastion at `/tmp/<product>_kubeconf.yaml`.

## How It Works

### 1. Infrastructure Provisioning (OpenTofu)

The QA Infra provisioning flow:

- After having env vars or files done ( .env, vars.tfvars )
- After your reach the entrypoint ( test_suites ) in any form ( docker,local,Jenkins... )

1. **Initializes OpenTofu** in `infrastructure/qainfra/`
2. **Creates workspace** with timestamp (e.g., `dsf-20250830221057`)
3. **Provisions resources** using remote modules from `qainfra-automation`:

### 2. Product Deployment (Ansible)

The framework then:

1. **Clones Ansible playbooks**
2. **Creates inventory file** with provisioned instance IPs:

   ```ini
   [all]
   master ansible_host=<master-public-ip>
   worker-0 ansible_host=<worker-public-ip>

   [all:vars]
   ansible_ssh_private_key_file=/path/to/aws_key.pem
   ansible_user=ec2-user
   ansible_ssh_common_args=-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null
   ```

3. **Runs ansible-playbook** with:
   - Product-specific playbook (k3s-playbook.yml or rke2-playbook.yml)
   - Version from `INSTALL_VERSION` environment variable
   - Unified configuration from `ansible/vars.yaml`

## Troubleshooting

### Common debug and verification steps that might help

### Check Infrastructure State

```bash
# Inside container or locally with OpenTofu installed
cd infrastructure/qainfra  cd /tmp/qainfra-tofu-dsf-YYYYMMDDHHMMSS
tofu workspace list
tofu workspace select dsf-YYYYMMDDHHMMSS
tofu show

 cd /tmp/qainfra-tofu-dsf-YYYYMMDDHHMMSS
 tofu show
```

### Verify Ansible Inventory

The framework creates debug output showing:

```bash
cd /tmp/qainfra-ansible
cat inventory.yml
```
```bash
ansible-inventory --list
```

```bash
ansible-inventory --graph
```
