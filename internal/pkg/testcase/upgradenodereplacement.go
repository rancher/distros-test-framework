package testcase

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/rancher/distros-test-framework/internal/pkg/aws"
	"github.com/rancher/distros-test-framework/internal/pkg/customflag"
	"github.com/rancher/distros-test-framework/internal/pkg/k8s"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/provisioning/legacy"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	agent  = "agent"
	master = "master"
)

func TestUpgradeReplaceNode(cluster *driver.Cluster,
	flags *customflag.FlagConfig,
) {
	version := flags.InstallMode.String()
	channel := flags.Channel.String()
	if version == "" {
		Expect(version).NotTo(BeEmpty(), "version/commit is empty")
	}

	if !isAWSCluster(cluster) {
		Skip("node replacement creates EC2 instances and is only supported on AWS")
	}

	awsClient := getAwsClient(cluster)
	keyErr := awsClient.UseInstanceSSHKey(context.Background(), cluster.ServerIPs[0])
	Expect(keyErr).NotTo(HaveOccurred(), "resolve source node SSH key before node replacement")

	// qainfra sets the uppercase form; legacy set the lowercase one via tfvars.
	resourceName := os.Getenv("RESOURCE_NAME")
	if resourceName == "" {
		resourceName = os.Getenv("resource_name")
	}

	// Bind removal to instance IDs captured now; IPs can be recycled by AWS later.
	oldIDs, idsErr := captureInstanceIDs(awsClient, cluster.ServerIPs, cluster.AgentIPs)
	Expect(idsErr).NotTo(HaveOccurred(), "capture old instance ids: %v", idsErr)

	// create and prepare the servers
	var newExternalServerIps, newPrivateServerIps []string
	newExternalServerIps, newPrivateServerIps = createAndPrepNodes(awsClient, cluster, server, resourceName)

	serverLeaderIP := cluster.ServerIPs[0]
	token, err := resources.FetchToken(cluster.Config.Product, serverLeaderIP)
	Expect(err).NotTo(HaveOccurred())

	serverErr := nodeReplaceServers(cluster, awsClient, serverLeaderIP, token,
		version, channel, resourceName, newExternalServerIps, newPrivateServerIps, oldIDs)
	Expect(serverErr).NotTo(HaveOccurred(), "replace server nodes: %v", serverErr)
	cluster.ServerIPs = newExternalServerIps
	resources.LogLevel("info", "Server control plane nodes replaced with ips: %s\n", newExternalServerIps)

	// replace agents only if exists.
	if len(cluster.AgentIPs) > 0 {
		nodeReplaceAgents(cluster, awsClient, version, channel, serverLeaderIP, token, resourceName, oldIDs)
	}
	// delete the last remaining server = leader.
	// Resolve the leader's node name pre-delete so the wait can demand its drainage
	// even while the Node object briefly lingers in the API after deletion.
	removedNode, nodeNameErr := nodeNameByIP(serverLeaderIP)
	Expect(nodeNameErr).NotTo(HaveOccurred(),
		"resolve node name for leader %s before deletion: %v", serverLeaderIP, nodeNameErr)

	delErr := deleteRemainServer(serverLeaderIP, awsClient, oldIDs)
	Expect(delErr).NotTo(HaveOccurred(), "delete old nodes: %v", delErr)
	resources.LogLevel("debug", "Last Server deleted ip: %s\n", serverLeaderIP)

	// Orphaned pods on removed nodes stay Running (and as service endpoints)
	// until GC; post-upgrade asserts would flake on those dead backends.
	convErr := waitWorkloadConvergence(removedNode, 5*time.Minute)
	Expect(convErr).NotTo(HaveOccurred(), "workload convergence after node removal: %v", convErr)

	clusterErr := validateClusterHealth()
	if clusterErr != nil {
		resources.LogLevel("error", "error validating cluster health: %w\n", clusterErr)
	}
}

func scpToNewNodes(cluster *driver.Cluster, nodeType string, newNodeIps []string) error {
	if nodeType != master && nodeType != agent {
		return resources.ReturnLogError("unsupported nodetype: %s\n", nodeType)
	}
	if newNodeIps == nil {
		return resources.ReturnLogError("newNodeIps should contain at least one ip\n")
	}

	if cluster.Config.Product != "k3s" && cluster.Config.Product != "rke2" {
		return resources.ReturnLogError("unsupported product: %s\n", cluster.Config.Product)
	}

	chanErr := make(chan error, len(newNodeIps))
	var wg sync.WaitGroup

	for _, ip := range newNodeIps {
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			// Fresh instances restart sshd while cloud-init finishes, so a scp can
			// hit a brief connection-reset window right after WaitForSSHReady passes.
			var err error
			for attempt := 1; attempt <= 3; attempt++ {
				if cluster.Config.Product == "k3s" {
					err = scpK3sFiles(cluster, nodeType, ip)
				} else {
					err = scpRke2Files(cluster, nodeType, ip)
				}
				if err == nil {
					return
				}
				resources.LogLevel("warn", "scp attempt %d/3 to %s failed: %v", attempt, ip, err)
				if attempt < 3 {
					time.Sleep(20 * time.Second)
				}
			}
			chanErr <- resources.ReturnLogError("error scp files to new node %s: %w\n", ip, err)
		}(ip)
	}
	wg.Wait()
	close(chanErr)

	var scpErrs []error
	for e := range chanErr {
		scpErrs = append(scpErrs, e)
	}
	if len(scpErrs) > 0 {
		return errors.Join(scpErrs...)
	}

	return nil
}

func scpRke2Files(cluster *driver.Cluster, nodeType, ip string) error {
	if nodeType != master && nodeType != agent {
		return resources.ReturnLogError("unsupported nodetype: %s\n", nodeType)
	}
	joinLocalPath := resources.BasePath() + fmt.Sprintf("/infrastructure/legacy/install/join_rke2_%s.sh", nodeType)
	joinRemotePath := fmt.Sprintf("/var/tmp/join_rke2_%s.sh", nodeType)

	if err := resources.RunScp(cluster, ip, []string{joinLocalPath}, []string{joinRemotePath}); err != nil {
		return resources.ReturnLogError("error running scp: %w with ip: %s", err, ip)
	}

	return nil
}

func scpK3sFiles(cluster *driver.Cluster, nodeType, ip string) error {
	if nodeType == agent {
		err := k3sAgentSCP(cluster, ip)
		if err != nil {
			return err
		}
	} else {
		err := k3sServerSCP(cluster, ip)
		if err != nil {
			return err
		}
	}

	return nil
}

func k3sAgentSCP(cluster *driver.Cluster, ip string) error {
	cisWorkerLocalPath := resources.BasePath() + "/infrastructure/legacy/k3s/worker/cis_worker_config.yaml"
	cisWorkerRemotePath := "/tmp/cis_worker_config.yaml"

	joinLocalPath := resources.BasePath() + fmt.Sprintf("/infrastructure/legacy/install/join_k3s_%s.sh", agent)
	joinRemotePath := fmt.Sprintf("/var/tmp/join_k3s_%s.sh", agent)

	return resources.RunScp(
		cluster,
		ip,
		[]string{cisWorkerLocalPath, joinLocalPath},
		[]string{cisWorkerRemotePath, joinRemotePath},
	)
}

func k3sServerSCP(cluster *driver.Cluster, ip string) error {
	cisMasterLocalPath := resources.BasePath() + "/infrastructure/legacy/k3s/master/cis_master_config.yaml"
	cisMasterRemotePath := "/tmp/cis_master_config.yaml"

	admissionConfigLocalPath := resources.BasePath() + "/infrastructure/legacy/k3s/master/admission-config.yaml"
	admissionConfigRemotePath := "/tmp/admission-config.yaml"

	auditLocalPath := resources.BasePath() + "/infrastructure/legacy/k3s/master/audit.yaml"
	auditRemotePath := "/tmp/audit.yaml"

	policyLocalPath := resources.BasePath() + "/infrastructure/legacy/k3s/master/policy.yaml"
	policyRemotePath := "/tmp/policy.yaml"

	ingressPolicyLocalPath := resources.BasePath() + "/infrastructure/legacy/k3s/master/ingresspolicy.yaml"
	ingressPolicyRemotePath := "/tmp/ingresspolicy.yaml"

	joinLocalPath := resources.BasePath() + fmt.Sprintf("/infrastructure/legacy/install/join_k3s_%s.sh", master)
	joinRemotePath := fmt.Sprintf("/var/tmp/join_k3s_%s.sh", master)

	return resources.RunScp(
		cluster,
		ip,
		[]string{
			cisMasterLocalPath,
			admissionConfigLocalPath,
			auditLocalPath,
			policyLocalPath,
			ingressPolicyLocalPath,
			joinLocalPath,
		},
		[]string{
			cisMasterRemotePath,
			admissionConfigRemotePath,
			auditRemotePath,
			policyRemotePath,
			ingressPolicyRemotePath,
			joinRemotePath,
		})
}

func nodeReplaceServers(
	cluster *driver.Cluster,
	a *aws.Client,
	serverLeaderIp, token, version, channel, resourceName string,
	newExternalServerIps, newPrivateServerIps []string,
	oldIDs oldNodeIDs,
) error {
	if token == "" {
		return resources.ReturnLogError("token not sent\n")
	}

	if len(newExternalServerIps) == 0 || len(newPrivateServerIps) == 0 {
		return resources.ReturnLogError("externalIps or privateIps empty\n")
	}

	// join the first new server.
	newFirstServerIP := newExternalServerIps[0]
	err := serverJoin(cluster, a, serverLeaderIp, token, version, channel, newFirstServerIP, newPrivateServerIps[0])
	if err != nil {
		resources.LogLevel("error", "error joining first server: %w\n", err)

		return err
	}

	// Point kubectl at the new first server before any removal so deleting the
	// server the kubeconfig used to target cannot cut off the API.
	resources.LogLevel("info", "Proceeding to update kubeconfig file to point to new first server join %s\n",
		newFirstServerIP)
	_, kbCfgErr := legacy.UpdateKubeConfig(newFirstServerIP, resourceName, cluster.Config.Product)
	if kbCfgErr != nil {
		return resources.ReturnLogError("error updating kubeconfig: %w with ip: %s", kbCfgErr, newFirstServerIP)
	}
	resources.LogLevel("debug", "Updated local kubeconfig with ip: %s", newFirstServerIP)

	nodeErr := validateNodeJoin(newFirstServerIP)
	if nodeErr != nil {
		resources.LogLevel("error", "error validating node join: %w with ip: %s", nodeErr, newFirstServerIP)

		return nodeErr
	}

	// Delete the old non-leader servers in order, the first one now; the leader goes last.
	oldServerIPs := cluster.ServerIPs
	if oldIP, ok := oldServerToRemove(oldServerIPs, 0); ok {
		if delErr := deleteRemainServer(oldIP, a, oldIDs); delErr != nil {
			resources.LogLevel("error", "error deleting server: %w\n", delErr)

			return delErr
		}
	}

	// join the rest of the servers and delete all except the leader.
	err = joinRemainServers(cluster, a, newExternalServerIps, newPrivateServerIps,
		oldServerIPs, serverLeaderIp, token, version, channel, oldIDs)
	if err != nil {
		return err
	}

	resources.LogLevel("info", "Updated kubeconfig for replacement cluster")

	return nil
}

func buildJoinCmd(
	cluster *driver.Cluster,
	nodetype, serverIp, token, version, channel, selfExternalIP, selfPrivateIP, installEnableOrBoth string,
) (string, error) {
	if nodetype != master && nodetype != agent {
		return "", resources.ReturnLogError("unsupported nodetype: %s\n", nodetype)
	}

	var flags string
	var installMode string
	if nodetype == master {
		flags = fmt.Sprintf("'%s'", os.Getenv("server_flags"))
	} else {
		flags = fmt.Sprintf("'%s'", os.Getenv("worker_flags"))
	}

	if strings.HasPrefix(version, "v") {
		installMode = fmt.Sprintf("INSTALL_%s_VERSION", strings.ToUpper(cluster.Config.Product))
	} else {
		installMode = fmt.Sprintf("INSTALL_%s_COMMIT", strings.ToUpper(cluster.Config.Product))
	}

	switch cluster.Config.Product {
	case "k3s":
		return buildK3sCmd(
			cluster, nodetype, serverIp, token, version, channel, selfExternalIP,
			selfPrivateIP, installMode, flags, installEnableOrBoth)
	case "rke2":
		return buildRke2Cmd(
			cluster, nodetype, serverIp, token, version, channel, selfExternalIP,
			selfPrivateIP, installMode, flags, installEnableOrBoth)
	default:
		return "", resources.ReturnLogError("unsupported product: %s\n", cluster.Config.Product)
	}
}

func buildK3sCmd(
	cluster *driver.Cluster,
	nodetype, serverIP, token, version, channel, selfExternalIP string,
	selfPrivateIP, installMode, flags, installEnableOrBoth string,
) (string, error) {
	var cmd string
	ipv6 := ""
	if nodetype == agent {
		cmd = fmt.Sprintf(
			"sudo /var/tmp/join_k3s_%s.sh '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' %s '%s' '%s' '%s'",
			nodetype,
			cluster.NodeOS,
			serverIP,
			token,
			selfExternalIP,
			selfPrivateIP,
			ipv6,
			installMode,
			version,
			channel,
			flags,
			os.Getenv("username"),
			os.Getenv("password"),
			installEnableOrBoth,
		)
	} else {
		datastoreEndpoint := cluster.Config.ExternalDb
		cmd = fmt.Sprintf(
			"sudo /var/tmp/join_k3s_%s.sh '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' %s '%s' '%s' '%s'",
			nodetype,
			cluster.NodeOS,
			serverIP,
			serverIP,
			token,
			selfExternalIP,
			selfPrivateIP,
			ipv6,
			installMode,
			version,
			channel,
			os.Getenv("datastore_type"),
			datastoreEndpoint,
			flags,
			os.Getenv("username"),
			os.Getenv("password"),
			installEnableOrBoth,
		)
	}

	return cmd, nil
}

func buildRke2Cmd(
	cluster *driver.Cluster,
	nodetype, serverIp, token, version, channel string,
	selfExternalIp, selfPrivateIp, installMode, flags, installEnableOrBoth string,
) (string, error) {
	installMethod := os.Getenv("install_method")
	var cmd string
	ipv6 := ""
	if nodetype == agent {
		cmd = fmt.Sprintf(
			"sudo /var/tmp/join_rke2_%s.sh '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' %s '%s' '%s' '%s'",
			nodetype,
			cluster.NodeOS,
			serverIp,
			token,
			selfExternalIp,
			selfPrivateIp,
			ipv6,
			installMode,
			version,
			channel,
			installMethod,
			flags,
			os.Getenv("username"),
			os.Getenv("password"),
			installEnableOrBoth,
		)
	} else {
		datastoreEndpoint := cluster.Config.ExternalDb
		arguments := fmt.Sprintf(
			"'%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' '%s' %s '%s' '%s' '%s'",
			cluster.NodeOS,
			serverIp,
			serverIp,
			token,
			selfExternalIp,
			selfPrivateIp,
			ipv6,
			installMode,
			version,
			channel,
			installMethod,
			os.Getenv("datastore_type"),
			datastoreEndpoint,
			flags,
			os.Getenv("username"),
			os.Getenv("password"),
			installEnableOrBoth,
		)
		cmd = fmt.Sprintf(
			"sudo /var/tmp/join_rke2_%s.sh %s", nodetype, arguments)
	}

	return cmd, nil
}

// oldServerToRemove returns the i-th old non-leader server to remove (the leader, index 0, goes last).
func oldServerToRemove(oldServerIPs []string, i int) (string, bool) {
	if i < 0 || i+1 >= len(oldServerIPs) {
		return "", false
	}

	return oldServerIPs[i+1], true
}

func joinRemainServers(
	cluster *driver.Cluster,
	a *aws.Client,
	newExternalServerIps,
	newPrivateServerIps,
	oldServerIPs []string,
	serverLeaderIp,
	token,
	version,
	channel string,
	oldIDs oldNodeIDs,
) error {
	for i := 1; i <= len(newExternalServerIps[1:]); i++ {
		privateIp := newPrivateServerIps[i]
		externalIp := newExternalServerIps[i]

		if oldIP, ok := oldServerToRemove(oldServerIPs, i); ok {
			if delErr := deleteRemainServer(oldIP, a, oldIDs); delErr != nil {
				resources.LogLevel("error", "error deleting server: %w\n for ip: %s", delErr, oldIP)

				return delErr
			}
		}

		joinErr := serverJoin(cluster, a, serverLeaderIp, token, version, channel, externalIp, privateIp)
		if joinErr != nil {
			resources.LogLevel("error", "error joining server: %w with ip: %s\n", joinErr, externalIp)

			return joinErr
		}

		validateJoinErr := validateNodeJoin(externalIp)
		if validateJoinErr != nil {
			resources.LogLevel("error", "error validating node join: %w with ip: %s", validateJoinErr, externalIp)

			return validateJoinErr
		}
	}

	return nil
}

func validateNodeJoin(ip string) error {
	node, err := resources.GetNodeNameByIP(ip)
	if err != nil {
		return resources.ReturnLogError("error getting node name by ip:%s %w\n", ip, err)
	}
	if node == "" {
		return resources.ReturnLogError("node not found\n")
	}
	node = strings.TrimSpace(node)

	resources.LogLevel("info", "Node joined: %s with ip: %s", node, ip)

	return nil
}

func serverJoinSlemicro(cluster *driver.Cluster,
	awsClient *aws.Client,
	serverLeaderIP, token, version, channel, newExternalIP, newPrivateIP string,
) error {
	// For slemicro nodes, we perform only 'install' step at this stage.
	resources.LogLevel("debug", "Running Install on: %s", newExternalIP)
	joinStepsErr := joinSteps(cluster, serverLeaderIP, token, version, channel,
		newExternalIP, newPrivateIP, "install")
	if joinStepsErr != nil {
		return resources.ReturnLogError("error installing product (k3s | rke2) %w\n", joinStepsErr)
	}

	// reboot nodes.
	rebootNodeAndWait(awsClient, newExternalIP)

	// enable service post reboot.
	resources.LogLevel("debug", "Enable Services on: %s", newExternalIP)
	enableErr := joinSteps(cluster, serverLeaderIP, token, version, channel,
		newExternalIP, newPrivateIP, "enable")
	if enableErr != nil {
		return resources.ReturnLogError("error enabling service for product (k3s | rke2) %w\n", enableErr)
	}

	return nil
}

func serverJoin(cluster *driver.Cluster,
	awsClient *aws.Client,
	serverLeaderIP, token, version, channel, newExternalIP, newPrivateIP string,
) error {
	if cluster.NodeOS == "slemicro" {
		return serverJoinSlemicro(cluster, awsClient, serverLeaderIP, token, version, channel, newExternalIP, newPrivateIP)
	}

	joinStepsErr := joinSteps(cluster, serverLeaderIP, token, version, channel,
		newExternalIP, newPrivateIP, "both")
	if joinStepsErr != nil {
		return resources.ReturnLogError("error joining node %w\n", joinStepsErr)
	}

	return nil
}

func joinSteps(cluster *driver.Cluster,
	serverLeaderIP, token, version, channel string,
	newExternalIP, newPrivateIP, installEnableOrBoth string,
) error {
	joinCmd, parseErr := buildJoinCmd(cluster, master, serverLeaderIP, token,
		version, channel, newExternalIP, newPrivateIP, installEnableOrBoth)
	if parseErr != nil {
		return resources.ReturnLogError("error parsing join command for join step: %s %w\n", installEnableOrBoth, parseErr)
	}
	var delayTime bool
	if installEnableOrBoth == "both" || installEnableOrBoth == "enable" {
		delayTime = true
	} else {
		delayTime = false
	}
	if executeErr := executeJoinCmd(joinCmd, newExternalIP, delayTime); executeErr != nil {
		return resources.ReturnLogError("error performing install or enable action on node: %s %w\n",
			installEnableOrBoth, executeErr)
	}

	return nil
}

func deleteRemainServer(ip string, a *aws.Client, oldIDs oldNodeIDs) error {
	if ip == "" {
		return resources.ReturnLogError("ip not sent\n")
	}

	return removeNode(ip, a, oldIDs)
}

// stopProductServicesCmd stops whichever k3s/rke2 unit exists so the node cannot re-register.
const stopProductServicesCmd = `for u in k3s k3s-agent rke2-server rke2-agent; do ` +
	`if systemctl cat "$u.service" >/dev/null 2>&1; then sudo systemctl stop "$u"; fi; done`

// stopServicesTimeout bounds the SSH stop; the shared SSH helpers have no deadline of their own.
const stopServicesTimeout = 90 * time.Second

const stopAttempts = 3

var stopRetryDelay = 5 * time.Second

var errNodeNotFound = errors.New("node not found")

// oldNodeIDs maps each pre-upgrade node IP to its instance ID, captured before any IP can be recycled.
type oldNodeIDs map[string]string

func captureInstanceIDs(a *aws.Client, ipLists ...[]string) (oldNodeIDs, error) {
	ids := oldNodeIDs{}
	for _, ips := range ipLists {
		for _, ip := range ips {
			id, err := a.InstanceIDByIP(ip)
			if err != nil {
				return nil, err
			}
			if id == "" {
				return nil, resources.ReturnLogError("no live instance found for node ip %s\n", ip)
			}
			ids[ip] = id
		}
	}

	return ids, nil
}

// nodeRemoval holds the steps of removeNode so the ordering and retry paths are testable.
type nodeRemoval struct {
	checkAPIReachable func(ip string) error
	resolveName       func(ip string) (string, error)
	resolveInstanceID func(ip string) (string, error)
	stopServices      func(ip string) error
	deleteNode        func(name string, mayDelete func() bool) error
	terminate         func(instanceID string) error
}

// removeNode stops the product service, deletes the Node, then terminates the instance.
// k3s 1.37+ re-registers a node deleted while it still runs; each step tolerates reruns.
func removeNode(ip string, a *aws.Client, oldIDs oldNodeIDs) error {
	return nodeRemoval{
		checkAPIReachable: ensureAPINotOnNode,
		resolveName:       nodeNameByIP,
		resolveInstanceID: a.InstanceIDByIP,
		stopServices: func(ip string) error {
			ctx, cancel := context.WithTimeout(context.Background(), stopServicesTimeout)
			defer cancel()

			return stopWithRetry(ctx, ip)
		},
		deleteNode: resources.DeleteNodeByNameIf,
		terminate:  a.TerminateInstanceByIDAndWait,
	}.run(ip, oldIDs[ip])
}

// stopWithRetry retries within ctx; the stop command is idempotent, so transient SSH errors are safe to repeat.
func stopWithRetry(ctx context.Context, ip string) error {
	var err error
	for attempt := 0; attempt < stopAttempts; attempt++ {
		if _, err = resources.RunCommandOnNodeContext(ctx, stopProductServicesCmd, ip); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(stopRetryDelay):
		}
	}

	return err
}

// run only ever terminates expectedID. A different live instance on ip means the IP was
// recycled, so it is left untouched and no service is stopped on it.
func (r nodeRemoval) run(ip, expectedID string) error {
	if expectedID == "" {
		return resources.ReturnLogError("no recorded instance id for %s, refusing to remove\n", ip)
	}

	if err := r.checkAPIReachable(ip); err != nil {
		return err
	}

	name, nameErr := r.resolveName(ip)
	if nameErr != nil && !errors.Is(nameErr, errNodeNotFound) {
		return resources.ReturnLogError("failed to resolve node name for %s: %w\n", ip, nameErr)
	}

	currentID, idErr := r.resolveInstanceID(ip)
	if idErr != nil {
		return resources.ReturnLogError("failed to resolve instance for %s: %w\n", ip, idErr)
	}

	if errors.Is(nameErr, errNodeNotFound) && currentID == expectedID {
		resources.LogLevel("warn", "no Node matches %s while instance %s is live; "+
			"assuming it was already deleted, a Node left behind will fail later checks\n", ip, expectedID)
	}

	switch currentID {
	case expectedID:
		if err := r.stopServices(ip); err != nil {
			resources.LogLevel("warn", "could not stop services on %s, continuing: %v\n", ip, err)
		}
	case "":
	default:
		// The Node resolved from this ip may be the other instance's, so never delete it.
		resources.LogLevel("warn", "ip %s now belongs to instance %s, not %s; leaving it and its Node untouched\n",
			ip, currentID, expectedID)
		name = ""
	}

	// Ownership is re-read before every delete; an empty owner is indeterminate pre-termination.
	if name != "" && currentID == expectedID {
		if err := r.deleteNode(name, r.instanceIs(ip, expectedID)); err != nil {
			return err
		}
		resources.LogLevel("debug", "Node %s (%s) delete step finished\n", name, ip)
	}

	if err := r.terminate(expectedID); err != nil {
		return err
	}
	resources.LogLevel("debug", "Instance %s (%s) deleted from cloud provider\n", expectedID, ip)

	if name == "" {
		return nil
	}

	// A final kubelet sync can recreate the Node just before termination. Delete it only
	// while no live instance holds the ip, so a replacement reusing the name is never hit.
	return r.deleteNode(name, r.instanceIs(ip, ""))
}

// instanceIs reports whether the live instance on ip is want ("" = none), re-read on every call.
func (r nodeRemoval) instanceIs(ip, want string) func() bool {
	return func() bool {
		id, err := r.resolveInstanceID(ip)

		return err == nil && id == want
	}
}

// ensureAPINotOnNode fails when kubectl targets the node being removed.
func ensureAPINotOnNode(ip string) error {
	server, err := resources.RunHostArgs("kubectl", "config", "view", "--minify", "-o",
		"jsonpath={.clusters[0].cluster.server}", "--kubeconfig="+resources.KubeConfigFile)
	if err != nil {
		return resources.ReturnLogError("failed to read kubeconfig server: %w\n", err)
	}
	targets, parseErr := kubeconfigTargetsNode(server, ip)
	if parseErr != nil {
		return resources.ReturnLogError("cannot tell if kubeconfig targets node %s: %w\n", ip, parseErr)
	}
	if targets {
		return resources.ReturnLogError(
			"kubeconfig server %s points at node %s being removed; point it at a surviving server first\n",
			server, ip)
	}

	return nil
}

// kubeconfigTargetsNode compares parsed IPs (IPv6 has many spellings) and errors when the
// endpoint is unusable so the caller fails closed.
func kubeconfigTargetsNode(server, ip string) (bool, error) {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil {
		return false, fmt.Errorf("invalid kubeconfig server %q: %w", server, err)
	}

	host := u.Hostname()
	if host == "" {
		return false, fmt.Errorf("kubeconfig server %q has no host", server)
	}

	hostIP, nodeIP := net.ParseIP(host), net.ParseIP(ip)
	if hostIP != nil && nodeIP != nil {
		return hostIP.Equal(nodeIP), nil
	}

	return strings.EqualFold(host, ip), nil
}

func nodeReplaceAgents(
	cluster *driver.Cluster,
	awsClient *aws.Client,
	version,
	channel,
	serverLeaderIp,
	token,
	resourceName string,
	oldIDs oldNodeIDs,
) {
	newExternalAgentIps, newPrivateAgentIps := createAndPrepNodes(awsClient, cluster, agent, resourceName)

	agentErr := replaceAgents(cluster, awsClient, serverLeaderIp, token, version, channel,
		newExternalAgentIps, newPrivateAgentIps, oldIDs)
	Expect(agentErr).NotTo(HaveOccurred(), "error replacing agents: %s", agentErr)
	cluster.AgentIPs = newExternalAgentIps

	resources.LogLevel("info", "Agent nodes replaced with ips: %s\n", newExternalAgentIps)
}

func replaceAgents(
	cluster *driver.Cluster,
	a *aws.Client,
	serverLeaderIp, token, version, channel string,
	newExternalAgentIps, newPrivateAgentIps []string,
	oldIDs oldNodeIDs,
) error {
	if token == "" {
		return resources.ReturnLogError("token not sent\n")
	}

	if len(newExternalAgentIps) == 0 || len(newPrivateAgentIps) == 0 {
		return resources.ReturnLogError("externalIps or privateIps empty\n")
	}

	if err := deleteAgents(a, cluster, oldIDs); err != nil {
		resources.LogLevel("error", "error deleting agent: %w\n", err)

		return err
	}

	for i, externalIp := range newExternalAgentIps {
		privateIp := newPrivateAgentIps[i]

		joinErr := joinAgent(cluster, a, serverLeaderIp, token, version, channel, externalIp, privateIp)
		if joinErr != nil {
			resources.LogLevel("error", "error joining agent: %w\n", joinErr)

			return joinErr
		}

		ip := externalIp
		if ip == "" {
			ip = privateIp
		}
		nodeErr := validateNodeJoin(ip)
		if nodeErr != nil {
			resources.LogLevel("error", "error validating node join: %w with ip: %s", nodeErr, ip)

			return nodeErr
		}
	}

	return nil
}

func deleteAgents(a *aws.Client, c *driver.Cluster, oldIDs oldNodeIDs) error {
	for _, ip := range c.AgentIPs {
		if err := removeNode(ip, a, oldIDs); err != nil {
			resources.LogLevel("error", "error deleting agent %s: %v\n", ip, err)

			return err
		}
	}

	return nil
}

func joinAgentSlemicro(cluster *driver.Cluster, awsClient *aws.Client,
	serverIp, token, version, channel, selfExternalIp, selfPrivateIp string,
) error {
	// For slemicro nodes, we perform only 'install' step at this stage.
	resources.LogLevel("debug", "Running Install step for ip: %s", selfExternalIp)
	cmd, parseErr := buildJoinCmd(cluster, agent, serverIp, token, version,
		channel, selfExternalIp, selfPrivateIp, "install")
	if parseErr != nil {
		return resources.ReturnLogError("error parsing install command: %w\n", parseErr)
	}

	if installErr := executeJoinCmd(cmd, selfExternalIp, false); installErr != nil {
		return resources.ReturnLogError("error on install step on agent node: %w\n", installErr)
	}

	// reboot nodes.
	rebootNodeAndWait(awsClient, selfExternalIp)

	// enable services post reboot.
	cmd, parseErr = buildJoinCmd(cluster, agent, serverIp, token, version,
		channel, selfExternalIp, selfPrivateIp, "enable")
	if parseErr != nil {
		return resources.ReturnLogError("error parsing enable commands: %w\n", parseErr)
	}
	if enableErr := executeJoinCmd(cmd, selfExternalIp, true); enableErr != nil {
		return resources.ReturnLogError("error enabling services during join of agent node: %w\n", enableErr)
	}

	return nil
}

func joinAgent(cluster *driver.Cluster, awsClient *aws.Client,
	serverIp, token, version, channel, selfExternalIp, selfPrivateIp string,
) error {
	if cluster.NodeOS == "slemicro" {
		return joinAgentSlemicro(cluster, awsClient, serverIp, token, version, channel, selfExternalIp, selfPrivateIp)
	}

	cmd, parseErr := buildJoinCmd(cluster, agent, serverIp, token, version,
		channel, selfExternalIp, selfPrivateIp, "both")
	if parseErr != nil {
		return resources.ReturnLogError("error parsing join(both) commands: %w\n", parseErr)
	}

	if joinErr := executeJoinCmd(cmd, selfExternalIp, true); joinErr != nil {
		return resources.ReturnLogError("error on step join(both) on agent node: %w\n", joinErr)
	}

	return nil
}

func executeJoinCmd(cmd, ip string, delayTime bool) error {
	if cmd == "" {
		return resources.ReturnLogError("cmd not sent\n")
	}
	if ip == "" {
		return resources.ReturnLogError("server IP not sent\n")
	}

	resources.LogLevel("debug", "Executing node join command on ip: %s", ip)
	res, err := resources.RunCommandOnNode(cmd, ip)
	if err != nil {
		return resources.ReturnLogError("error running cmd on node: %w\n", err)
	}

	res = strings.TrimSpace(res)
	if strings.Contains(res, "service failed") {
		resources.LogLevel("error", "join node response: %s\n", res)

		return resources.ReturnLogError("error joining node: %s\n", res)
	}

	if delayTime {
		delay := time.After(40 * time.Second)
		// delay not meant to wait if node is joined, but rather to give time for all join process to complete under the hood
		<-delay
	}

	return nil
}

// nodeNameByIP resolves the k8s node name whose addresses include the given IP,
// retrying so a transient API error cannot silently disable the drainage wait.
func nodeNameByIP(ip string) (string, error) {
	k8sC, err := k8s.AddClient()
	if err != nil {
		return "", fmt.Errorf("error adding k8s client: %w", err)
	}

	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			time.Sleep(5 * time.Second)
		}
		name, resolveErr := findNodeNameByIP(k8sC.Clientset, ip)
		if resolveErr == nil {
			return name, nil
		}
		if errors.Is(resolveErr, errNodeNotFound) {
			return "", resolveErr
		}
		lastErr = resolveErr
		resources.LogLevel("warn", "resolve node name attempt %d/3 for %s failed: %v", attempt, ip, resolveErr)
	}

	return "", lastErr
}

func addressesEqual(a, b string) bool {
	pa, pb := net.ParseIP(a), net.ParseIP(b)
	if pa != nil && pb != nil {
		return pa.Equal(pb)
	}

	return a == b
}

func findNodeNameByIP(cs kubernetes.Interface, ip string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	nodeList, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list nodes: %w", err)
	}
	for i := range nodeList.Items {
		for _, addr := range nodeList.Items[i].Status.Addresses {
			if addressesEqual(addr.Address, ip) {
				return nodeList.Items[i].Name, nil
			}
		}
	}

	return "", fmt.Errorf("%w with address %s", errNodeNotFound, ip)
}

// waitWorkloadConvergence blocks until removedNode is fully drained (absent from
// the API, pods and endpoints) and no workload references a nonexistent node.
func waitWorkloadConvergence(removedNode string, timeout time.Duration) error {
	if removedNode == "" {
		return errors.New("removed node name is required for the convergence wait")
	}

	k8sC, err := k8s.AddClient()
	if err != nil {
		return fmt.Errorf("error adding k8s client: %w", err)
	}

	deadline := time.Now().Add(timeout)
	var lastDetail string
	for {
		converged, detail, checkErr := workloadsOnLiveNodes(k8sC.Clientset, removedNode)
		switch {
		case checkErr != nil:
			lastDetail = fmt.Sprintf("check error: %v", checkErr)
			resources.LogLevel("warn", "convergence check failed, retrying: %v", checkErr)
		case converged:
			resources.LogLevel("info", "Workloads converged: no pod or endpoint references a removed node")
			return nil
		default:
			lastDetail = detail
			resources.LogLevel("debug", "Waiting workload convergence: %s", detail)
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("workloads did not converge within %s, last state: %s", timeout, lastDetail)
		}
		time.Sleep(10 * time.Second)
	}
}

func workloadsOnLiveNodes(cs kubernetes.Interface, removedNode string) (converged bool, detail string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	nodeList, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, "", fmt.Errorf("list nodes: %w", err)
	}
	liveNodes := make(map[string]bool, len(nodeList.Items))
	for i := range nodeList.Items {
		liveNodes[nodeList.Items[i].Name] = true
	}
	// The deleted Node object can linger in the API; never count it as live.
	if removedNode != "" {
		if liveNodes[removedNode] {
			return false, fmt.Sprintf("removed node %s still present in the API", removedNode), nil
		}
		delete(liveNodes, removedNode)
	}

	podList, err := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, "", fmt.Errorf("list pods: %w", err)
	}
	for i := range podList.Items {
		pod := &podList.Items[i]
		if pod.Spec.NodeName != "" && !liveNodes[pod.Spec.NodeName] {
			return false, fmt.Sprintf("pod %s/%s still on removed node %s",
				pod.Namespace, pod.Name, pod.Spec.NodeName), nil
		}
	}

	sliceList, err := cs.DiscoveryV1().EndpointSlices("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, "", fmt.Errorf("list endpointslices: %w", err)
	}
	for i := range sliceList.Items {
		slice := &sliceList.Items[i]
		for j := range slice.Endpoints {
			nodeName := slice.Endpoints[j].NodeName
			if nodeName != nil && *nodeName != "" && !liveNodes[*nodeName] {
				return false, fmt.Sprintf("endpointslice %s/%s targets removed node %s",
					slice.Namespace, slice.Name, *nodeName), nil
			}
		}
	}

	return true, "", nil
}

func validateClusterHealth() error {
	k8sC, err := k8s.AddClient()
	if err != nil {
		return fmt.Errorf("error adding k8s client: %w", err)
	}

	ok, err := k8sC.CheckClusterHealth(0)
	if err != nil {
		return fmt.Errorf("error checking cluster health: %w", err)
	}
	if !ok {
		return errors.New("cluster is not healthy")
	}

	return nil
}

func rebootEc2Instance(awsClient *aws.Client, ip string) {
	serverInstanceID, getErr := awsClient.GetInstanceIDByIP(ip)
	Expect(getErr).NotTo(HaveOccurred())

	resources.LogLevel("debug", "Rebooting instance id: %s", serverInstanceID)
	rebootError := awsClient.RebootInstance(serverInstanceID)
	Expect(rebootError).NotTo(HaveOccurred())
}

// isAWSCluster reports whether the cluster was provisioned on AWS; other providers carry no region.
func isAWSCluster(cluster *driver.Cluster) bool {
	return cluster.Aws.Region != ""
}

// optionalAwsClient returns nil on non-AWS clusters so callers can fall back to in-guest actions.
func optionalAwsClient(cluster *driver.Cluster) *aws.Client {
	if !isAWSCluster(cluster) {
		return nil
	}

	return getAwsClient(cluster)
}

// rebootViaSSH reboots a node from inside the guest; the delay lets the SSH command return first.
func rebootViaSSH(ip string) {
	_, err := resources.RunCommandOnNode("sudo nohup sh -c 'sleep 5 && reboot' >/dev/null 2>&1 &", ip)
	Expect(err).NotTo(HaveOccurred(), "schedule reboot on %s", ip)
	// Let the node actually go down before polling SSH, or the check passes on the old boot.
	time.Sleep(30 * time.Second)
}

func rebootNodeAndWait(awsClient *aws.Client, ip string) {
	if awsClient == nil {
		rebootViaSSH(ip)
	} else {
		rebootEc2Instance(awsClient, ip)
	}

	sshErr := resources.WaitForSSHReady(ip)
	Expect(sshErr).NotTo(HaveOccurred())
}

func getAwsClient(cluster *driver.Cluster) *aws.Client {
	awsClient, err := aws.AddClient(cluster)
	Expect(err).NotTo(HaveOccurred(), "error adding aws nodes: %s", err)

	return awsClient
}

func prepSlemicro(awsClient *aws.Client, ip, nodeOS string) {
	resources.LogLevel("debug", "Pre-install Setup for nodeOS: %s on ip: %s for selinux", nodeOS, ip)

	cmd := "sudo transactional-update setup-selinux"
	resources.LogLevel("debug", "Running cmd: %s on ip: %s", cmd, ip)
	_, updateErr := resources.RunCommandOnNode(cmd, ip)
	Expect(updateErr).NotTo(HaveOccurred())

	rebootNodeAndWait(awsClient, ip)
}

func prepSlemicroNodes(ips []string, nodeOS string, awsClient *aws.Client) {
	if nodeOS == "slemicro" {
		for _, ip := range ips {
			prepSlemicro(awsClient, ip, nodeOS)
		}
	}
}

func getNodeNames(cluster *driver.Cluster, resourceName, nodeType string) []string {
	var nodeNames []string
	nodeCount := len(cluster.ServerIPs)
	if nodeType == "agent" {
		nodeCount = len(cluster.AgentIPs)
	}
	for i := 0; i < nodeCount; i++ {
		nodeNames = append(nodeNames, fmt.Sprintf("%s-%s-replace%d", resourceName, nodeType, i+1))
	}

	return nodeNames
}

func createAndPrepNodes(awsClient *aws.Client, cluster *driver.Cluster, nodeType, resourceName string) (
	newExternalIps []string, newPrivateIps []string,
) {
	// create aws ec2 instances
	names := getNodeNames(cluster, resourceName, nodeType)
	newExternalIps, newPrivateIps, instanceIds, createErr := awsClient.CreateInstances(names...)
	Expect(createErr).NotTo(HaveOccurred(), "create instances: %v", createErr)
	resources.LogLevel("debug", "Created %s nodes with public ips: %s and ids: %s\n",
		nodeType, newExternalIps, instanceIds)
	prepComplete := false
	defer func() {
		if prepComplete {
			return
		}
		resources.LogLevel("warn", "Cleaning up unprepared %s instances outside Tofu state: %v",
			nodeType, instanceIds)
		if cleanupErr := awsClient.DeleteInstances(instanceIds...); cleanupErr != nil {
			resources.LogLevel("error", "error cleaning up unprepared %s instances: %v",
				nodeType, cleanupErr)
		}
	}()

	// EC2 status checks don't mean sshd is up with the key authorized — scp'ing
	// immediately fails with Permission denied while cloud-init still runs.
	for _, ip := range newExternalIps {
		sshErr := resources.WaitForSSHReadyWithTimeout(ip, 10*time.Minute)
		Expect(sshErr).NotTo(HaveOccurred(), "ssh not ready on new node %s: %v", ip, sshErr)

		// sshd can still restart while cloud-init applies config, resetting the
		// scp connections that follow — require first boot to settle before scp.
		settleCmd := "if ! command -v cloud-init >/dev/null 2>&1; then echo NO_CLOUD_INIT; " +
			"elif sudo timeout 300 cloud-init status --wait >/dev/null 2>&1 || [ $? -eq 2 ]; then echo SETTLED; " +
			"else echo SETTLE_FAIL; fi"
		out, settleErr := resources.RunCommandOnNode(settleCmd, ip)
		if strings.Contains(out, "NO_CLOUD_INIT") {
			resources.LogLevel("debug", "cloud-init absent on %s; skipping settle wait", ip)
		} else {
			Expect(settleErr).NotTo(HaveOccurred(), "cloud-init settle check failed on %s: %v", ip, settleErr)
			Expect(out).To(ContainSubstring("SETTLED"), "cloud-init did not settle on %s within 5m: %s", ip, out)
		}
	}

	// If node os is slemicro prep/update it and reboot the node
	prepSlemicroNodes(newExternalIps, cluster.NodeOS, awsClient)

	// scp needed files to the new nodes
	var scpErr error
	if nodeType == agent {
		scpErr = scpToNewNodes(cluster, nodeType, newExternalIps)
	} else {
		scpErr = scpToNewNodes(cluster, master, newExternalIps)
	}
	Expect(scpErr).NotTo(HaveOccurred(), "scp files to new nodes: %v", scpErr)
	resources.LogLevel("info", "Scp files to new %s nodes done\n", nodeType)

	prepComplete = true

	return newExternalIps, newPrivateIps
}
