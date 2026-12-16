package testcase

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/aws"
	"github.com/rancher/distros-test-framework/internal/pkg/rancher"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/gomega"
)

// Provision types: custom registers EC2 nodes the test launches; nodedriver lets Rancher create them in pools.
const (
	ProvisionTypeCustom     = "custom"
	ProvisionTypeNodeDriver = "nodedriver"
)

// kube runs kubectl against one downstream cluster; a nil *kube is a cluster that is not reachable yet.
type kube struct {
	via string // where kubectl runs, for logs
	run func(ctx context.Context, args []string) (string, error)
}

func (k *kube) kubectl(timeout time.Duration, args ...string) (string, error) {
	if k == nil {
		return "", errors.New("cluster not reachable yet")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	return k.run(ctx, args)
}

// nodeKube runs the server node's own kubectl over SSH.
func nodeKube(product, ip string) *kube {
	return &kube{via: "node " + ip, run: func(ctx context.Context, args []string) (string, error) {
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = resources.ShellQuote(a)
		}

		return resources.RunCommandOnNodeContext(ctx, downstreamKubectl(product)+" "+strings.Join(quoted, " "), ip)
	}}
}

// rancherKube runs kubectl locally through Rancher's cluster proxy, for nodes the test has no SSH key for.
// The kubeconfig is generated at the first call, since Rancher may not offer one right after creation.
func (r *RancherDay1) rancherKube(name, clusterID string) *kube {
	var mu sync.Mutex
	path := ""

	return &kube{via: "rancher kubeconfig", run: func(ctx context.Context, args []string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if path == "" {
			cfg, err := r.api.GenerateKubeconfig(ctx, clusterID)
			if err != nil {
				return "", err
			}
			file := filepath.Join(r.kubeconfigDir, name+".yaml")
			if err = os.WriteFile(file, []byte(cfg), 0o600); err != nil {
				return "", fmt.Errorf("write kubeconfig of %s: %w", name, err)
			}
			path = file
		}

		return resources.RunHostArgsQuietContext(ctx, "kubectl", append([]string{"--kubeconfig=" + path}, args...)...)
	}}
}

// startNodeDriverProvisioning creates every version's cluster with Amazon EC2 machine pools, one pool per
// PROVISION_NODES group; Rancher creates the instances, tagged with the run ID for cleanup.
func (r *RancherDay1) startNodeDriverProvisioning() {
	var credential string
	err := InterceptGomegaFailure(func() { credential = r.prepareNodeDriver() })
	for _, t := range r.targets {
		t.customErr = err
		if err == nil {
			t.customErr = InterceptGomegaFailure(func() { r.createNodeDriverCluster(t, credential) })
		}
	}
}

// prepareNodeDriver checks the amazonec2 driver, builds the machine config from TFVARS and creates the cloud
// credential, which stays in Rancher and goes with the host cluster.
func (r *RancherDay1) prepareNodeDriver() string {
	ctx := context.Background()
	active, err := rancherKubectl("get", "nodedrivers.management.cattle.io", "amazonec2", "-o", "jsonpath={.spec.active}")
	Expect(err).NotTo(HaveOccurred(), "read the amazonec2 node driver")
	Expect(active).To(Equal("true"), "the amazonec2 node driver is not active in rancher")
	Expect(r.RunID).NotTo(BeEmpty(), "no qainfra run ID to tag the node-driver instances with")
	Expect(r.ensureAWSClient()).To(Succeed())
	// Marked before any instance exists, so destroy.sh sweeps them even if this process is killed.
	Expect(r.awsClient.MarkTaggedRun()).To(Succeed(), "mark the run for the tagged-instance sweep")

	a := r.cluster.Aws
	sg, err := r.awsClient.SecurityGroupName(ctx, a.SgId)
	Expect(err).NotTo(HaveOccurred())
	r.machineConfig = rancher.EC2MachineConfig{
		Region: a.Region, Zone: zoneLetter(a.AvailabilityZone, a.Region), VPCID: a.VPCID, SubnetID: a.Subnets,
		SecurityGroup: sg, AMI: a.Ami, InstanceType: a.InstanceClass, RootSize: a.VolumeSize,
		VolumeType: a.VolumeType, SSHUser: r.cluster.SSH.User,
		Tags: map[string]string{driver.RunTagKey: r.RunID, "Team": "distros-qa"},
	}
	r.kubeconfigDir, err = os.MkdirTemp("", "day1-kubeconfig-")
	Expect(err).NotTo(HaveOccurred())

	credential, err := r.api.CreateAmazonEC2Credential(ctx, r.ResourceName+"-aws", a.AccessKeyID, a.SecretAccessKey,
		a.Region)
	Expect(err).NotTo(HaveOccurred())
	resources.LogLevel("info", "Created rancher cloud credential %s for the amazonec2 node driver", credential)

	return credential
}

// nodeDriverClusterName is e.g. agr1372-1374rc4-rke2-prov: Rancher names each machine, and so its EC2
// instance, <cluster>-<pool>-<suffix>, and hashes names over 63 characters.
func nodeDriverClusterName(prefix, version, product string) string {
	v, _, _ := strings.Cut(strings.TrimPrefix(version, "v"), "+")
	short := strings.ToLower(strings.NewReplacer(".", "", "-", "").Replace(v))
	prefix = strings.Trim(invalidNameChars.ReplaceAllString(strings.ToLower(prefix), "-"), "-")
	if prefix == "" {
		prefix = "day1"
	}

	return prefix + "-" + short + "-" + product + "-prov"
}

var invalidNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// zoneLetter turns us-east-2a into the "a" the EC2 machine config takes; empty is the driver's default zone.
func zoneLetter(zone, region string) string {
	if z := strings.TrimPrefix(zone, region); len(z) == 1 {
		return z
	}

	return "a"
}

func (r *RancherDay1) createNodeDriverCluster(t *day1Target, credential string) {
	pools := rancher.Pools(r.ProvisionNodes)
	var layout []string
	for i := range pools {
		pools[i].MachineConfig = fmt.Sprintf("%s-pool%d", t.custom, i+1)
		manifest, err := rancher.EC2MachineConfigManifest(pools[i].MachineConfig, &r.machineConfig)
		Expect(err).NotTo(HaveOccurred())
		applyRancherManifest(pools[i].MachineConfig, manifest)
		layout = append(layout, fmt.Sprintf("%s=%s:%d", pools[i].Name, strings.Join(pools[i].Roles, "+"),
			pools[i].Quantity))
	}
	manifest, err := rancher.NodeDriverClusterManifest(t.custom, t.Version, t.ProvisionCNI, credential, pools)
	Expect(err).NotTo(HaveOccurred())
	applyRancherManifest(t.custom, manifest)
	t.customID = waitManagementCluster(t.custom)
	t.customKube = r.rancherKube(t.custom, t.customID)
	resources.LogLevel("info", "Node-driver cluster %s on %s: machine pools %s", t.custom, t.Version,
		strings.Join(layout, ", "))
}

// trackTaggedInstances records the instances Rancher created for this run, so cleanup terminates them.
func (r *RancherDay1) trackTaggedInstances() {
	if r.ProvisionType != ProvisionTypeNodeDriver || r.awsClient == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ids, err := r.awsClient.TrackTaggedInstances(ctx, r.RunID)
	if err != nil {
		resources.LogLevel("warn", "track node-driver instances: %v", err)
		return
	}
	resources.LogLevel("debug", "Node-driver instances tagged %s=%s: %v", driver.RunTagKey, r.RunID, ids)
}

// deleteNodeDriverClusters deletes the node-driver clusters so Rancher removes its machines and key pairs
// itself and can't replace instances that cleanup terminates.
func (r *RancherDay1) deleteNodeDriverClusters() {
	if r.ProvisionType != ProvisionTypeNodeDriver {
		return
	}
	var names []string
	for _, t := range r.targets {
		if t.customID != "" {
			names = append(names, t.custom)
		}
	}
	if len(names) == 0 {
		return
	}
	args := append([]string{
		"delete", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace,
		"--ignore-not-found", "--wait=false",
	}, names...)
	out, err := rancherKubectl(args...)
	logCommand("Delete node-driver clusters", kubectlLine(args...), out, err)
	if err != nil {
		return
	}
	if gerr := InterceptGomegaFailure(func() {
		Eventually(func() (string, error) {
			return rancherKubectl(append([]string{
				"get", "clusters.provisioning.cattle.io", "-n",
				rancher.FleetNamespace, "--ignore-not-found", "-o", "name",
			}, names...)...)
		}, "10m", "20s").Should(BeEmpty())
	}); gerr != nil {
		resources.LogLevel("warn", "node-driver clusters not deleted, terminating their instances by tag: %v", gerr)
	}
}

// cleanupNodeDriver deletes the clusters, then tracks whatever instances are left for termination.
func (r *RancherDay1) cleanupNodeDriver() []string {
	r.deleteNodeDriverClusters()
	r.trackTaggedInstances()
	if r.kubeconfigDir != "" {
		_ = os.RemoveAll(r.kubeconfigDir)
	}

	return aws.TrackedInstanceIDs()
}
