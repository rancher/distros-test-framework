package testcase

import (
	"strings"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/gomega"
)

type testData struct {
	Namespace string
	Label     string
	SVC       string
	Expected  string
}

func TestIngressDualStack(cluster *driver.Cluster, deleteWorkload bool) {
	err := resources.ManageWorkload("apply", "dualstack-ingress.yaml")
	Expect(err).NotTo(HaveOccurred())

	td := testData{
		Namespace: "default",
		Label:     "app=dualstack-ing",
		Expected:  "dualstack-ing-ds",
	}

	assert.PodStatusRunning(td.Namespace, td.Label)

	ingressIPs, err := resources.FetchIngressIP(td.Namespace)
	Expect(err).NotTo(HaveOccurred(), "Ingress ip is not returned")

	// Curl from a cluster node: traefik publishes its ClusterIP in the ingress status, which the bastion cannot reach.
	nodeIP := curlNodeIP(cluster)
	for _, ingressIP := range ingressIPs {
		if resources.IsIPv6(ingressIP) {
			ingressIP = resources.EncloseSqBraces(ingressIP)
		}
		err = assert.ValidateOnNode(nodeIP,
			"curl -sL -H 'Host: test1.com' http://"+ingressIP+"/name.html",
			td.Expected)
		Expect(err).NotTo(HaveOccurred())
	}

	if deleteWorkload {
		err = resources.ManageWorkload("delete", "dualstack-ingress.yaml")
		Expect(err).NotTo(HaveOccurred())
	}
}

func TestNodePort(cluster *driver.Cluster, deleteWorkload bool) {
	err := resources.ManageWorkload("apply", "dualstack-nodeport.yaml")
	Expect(err).NotTo(HaveOccurred())

	td := testData{
		Namespace: "default",
		Label:     "app=dualstack-nodeport",
		SVC:       "dualstack-nodeport-svc",
		Expected:  "dualstack-nodeport-deployment",
	}

	assert.PodStatusRunning(td.Namespace, td.Label)
	testServiceNodePortDualStack(cluster, td)

	if deleteWorkload {
		err = resources.ManageWorkload("delete", "dualstack-nodeport.yaml")
		Expect(err).NotTo(HaveOccurred())
	}
}

func TestClusterIPsInCIDRRange(cluster *driver.Cluster, deleteWorkload bool) {
	err := resources.ManageWorkload("apply", "dualstack-clusterip.yaml")
	Expect(err).NotTo(HaveOccurred())

	td := testData{
		Namespace: "default",
		Label:     "app=clusterip-demo",
		SVC:       "clusterip-svc-demo",
	}

	assert.PodStatusRunning(td.Namespace, td.Label)
	testIPsInCIDRRange(cluster, td.Label, td.SVC)

	if deleteWorkload {
		err = resources.ManageWorkload("delete", "dualstack-clusterip.yaml")
		Expect(err).NotTo(HaveOccurred())
	}
}

// TestIPFamiliesDualStack SSHes to the first server's provisioned address, not a node
// ExternalIP: IPv6-first nodes may report only IPv6 external IPs, unreachable from the runner.
func TestIPFamiliesDualStack(cluster *driver.Cluster, deleteWorkload bool) {
	Expect(cluster.ServerIPs).NotTo(BeEmpty(), "no server IPs recorded for the cluster")
	err := resources.ManageWorkload("apply", "dualstack-multi.yaml")
	Expect(err).NotTo(HaveOccurred())

	// Dual-stack services list the cluster's primary family first; the built-in
	// kubernetes service carries it (IPv6 on IPv6-first clusters).
	primary, famErr := resources.RunCommandHost("kubectl get svc kubernetes -n default " +
		"-o jsonpath='{.spec.ipFamilies[0]}' --kubeconfig=" + resources.KubeConfigFile)
	Expect(famErr).NotTo(HaveOccurred(), famErr)
	dualFamilies := `"IPv4","IPv6"`
	if strings.TrimSpace(primary) == "IPv6" {
		dualFamilies = `"IPv6","IPv4"`
	}

	services := []string{"v4", "v6", "require-dual", "prefer-dual"}
	expectedIPFamily := []string{
		`"ipFamilies":["IPv4"],"ipFamilyPolicy":"SingleStack"`,
		`"ipFamilies":["IPv6"],"ipFamilyPolicy":"SingleStack"`,
		`"ipFamilies":[` + dualFamilies + `],"ipFamilyPolicy":"RequireDualStack"`,
		`"ipFamilies":[` + dualFamilies + `],"ipFamilyPolicy":"PreferDualStack"`,
	}
	td := testData{
		Namespace: "default",
		Label:     "app=MyDualApp",
		SVC:       "httpd-deployment",
		Expected:  "It works!",
	}

	assert.PodStatusRunning(td.Namespace, td.Label)

	for i, svc := range services {
		td.SVC = "my-service-"
		td.SVC += svc
		testServiceClusterIPs(td, curlNodeIP(cluster))

		cmd := "kubectl get svc " + td.SVC + " -n " + td.Namespace +
			" -o jsonpath='{range .items[*]}{.spec}' --kubeconfig=" + resources.KubeConfigFile
		res, err2 := resources.RunCommandHost(cmd)
		Expect(err2).NotTo(HaveOccurred(), err2)
		Expect(res).To(ContainSubstring(expectedIPFamily[i]))
	}

	if deleteWorkload {
		err = resources.ManageWorkload("delete", "dualstack-multi.yaml")
		Expect(err).NotTo(HaveOccurred())
	}
}

func TestIngressWithPodRestartAndNetPol(cluster *driver.Cluster, deleteWorkload bool) {
	err := resources.ManageWorkload("apply", "k3s_issue_10053_ns.yaml",
		"k3s_issue_10053_pod1.yaml", "k3s_issue_10053_pod2.yaml")
	Expect(err).NotTo(HaveOccurred(), "failed to deploy initial manifests")

	var serverPodIP string
	filters := map[string]string{"namespace": "test-k3s-issue-10053"}

	Eventually(func(g Gomega) {
		pods, poderr := resources.GetPodsFiltered(filters)
		g.Expect(poderr).NotTo(HaveOccurred())
		g.Expect(pods).NotTo(BeEmpty())

		for i := range pods {
			processPodStatus(cluster, g, &pods[i], assert.PodAssertRestart(), assert.PodAssertReady())
			if pods[i].Name == "server" {
				serverPodIP = pods[i].IP
			}
		}
	}, "120s", "5s").Should(Succeed())

	assert.ValidateIntraNSPodConnectivity("test-k3s-issue-10053", "client", serverPodIP, "Hostname: server")

	// Deploy network policy that explicitly allows access to the server pod
	err = resources.ManageWorkload("apply", "k3s_issue_10053_netpol.yaml")
	Expect(err).NotTo(HaveOccurred(), "whoami pod failed to deploy")

	// Ensure connectivity from client pod to server pod BEFORE restarting the server
	assert.ValidateIntraNSPodConnectivity("test-k3s-issue-10053", "client", serverPodIP, "Hostname: server")

	// Redeploy server pod and ensure it is up and running again. Retrieve its new IP.
	err = resources.ManageWorkload("delete", "k3s_issue_10053_pod1.yaml")
	Expect(err).NotTo(HaveOccurred(), "whoami pod failed to delete")
	err = resources.ManageWorkload("apply", "k3s_issue_10053_pod1.yaml")
	Expect(err).NotTo(HaveOccurred(), "whoami pod failed to redeploy")

	Eventually(func(g Gomega) {
		pods, poderr := resources.GetPodsFiltered(filters)
		g.Expect(poderr).NotTo(HaveOccurred())
		g.Expect(pods).NotTo(BeEmpty())

		for i := range pods {
			processPodStatus(cluster, g, &pods[i], assert.PodAssertRestart(), assert.PodAssertReady())
			if pods[i].Name == "server" {
				serverPodIP = pods[i].IP
			}
		}
	}, "120s", "5s").Should(Succeed())

	// Ensure connectivity from client pod to server pod AFTER restarting the server
	assert.ValidateIntraNSPodConnectivity("test-k3s-issue-10053", "client", serverPodIP, "Hostname: server")

	if deleteWorkload {
		err = resources.ManageWorkload("delete", "k3s_issue_10053_ns.yaml")
		Expect(err).NotTo(HaveOccurred())
	}
}

// curlNodeIP prefers an agent: with ETCD_ONLY_NODES the first server may run no kubelet or CNI,
// so it cannot reach cluster IPs.
func curlNodeIP(cluster *driver.Cluster) string {
	if len(cluster.AgentIPs) > 0 {
		return cluster.AgentIPs[0]
	}

	return cluster.ServerIPs[0]
}
