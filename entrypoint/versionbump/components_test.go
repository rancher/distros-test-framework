//go:build components

package versionbump

import (
	"fmt"
	"strings"

	"github.com/rancher/distros-test-framework/entrypoint"
	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	. "github.com/rancher/distros-test-framework/internal/pkg/customflag"
	. "github.com/rancher/distros-test-framework/internal/pkg/template"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"

	. "github.com/onsi/ginkgo/v2"
)

const (
	kgn                     = "kubectl get node -o yaml"
	getCharts               = "sudo cat /var/lib/rancher/rke2/data/*/charts/*"
	metricsServer           = kgn + " : | grep 'metrics-server' -A1, "
	containerd              = kgn + " : | grep containerd -A1, "
	localPath               = kgn + " : | grep local-path -A1, "
	traefik                 = kgn + " : | grep traefik  -A1, "
	klipperLB               = kgn + " : | grep klipper -A5"
	corednsCharts           = getCharts + " | grep 'rke2-coredns', "
	ingressControllerCharts = getCharts + " | grep 'rke2-ingress-nginx', "
	metricsCharts           = getCharts + " | grep 'rke2-metrics-server', "
	runtimeClasses          = getCharts + " | grep 'rke2-runtimeclasses', "
	snapshotController      = getCharts + " | grep 'rke2-snapshot-controller', "
	snapshotValidation      = getCharts + " | grep 'rke2-snapshot-validation-webhook', "
	traefikCharts           = getCharts + " | grep 'rke2-traefik', "
	harvesterCloud          = getCharts + " | grep 'harvester-cloud-provider', "
	harvesterCsi            = getCharts + " | grep 'harvester-csi-driver', "
	vSphereCpi              = getCharts + " | grep 'vsphere-cpi', "
	vSphereCsi              = getCharts + " | grep 'vsphere-csi' "
)

// replaceLastValue replaces the final comma-separated value in the expected-value
// list with val, used to override the auto-detected ingress-controller expectation.
func replaceLastValue(expectedValues, val string) string {
	if strings.TrimSpace(expectedValues) == "" {
		return expectedValues
	}

	parts := strings.Split(expectedValues, ",")
	parts[len(parts)-1] = val

	return strings.Join(parts, ",")
}

var _ = Describe("Components Version Upgrade:", func() {
	It("Start Up with no issues", func() {
		testcase.TestBuildCluster(cluster)
	})

	It("Validate Node", func() {
		testcase.TestNodeStatus(
			cluster,
			assert.NodeAssertReadyStatus(),
			nil)
	})

	It("Validate Pod", func() {
		testcase.TestPodStatus(
			cluster,
			assert.PodAssertRestart(),
			assert.PodAssertReady())
	})

	runc := fmt.Sprintf("(sudo find /var/lib/rancher/%s/data/ -type f -name runc -exec {} --version \\;) , ", cluster.Config.Product)
	crictl := "sudo /var/lib/rancher/rke2/bin/crictl -v, "

	// test decription and cmds generated based on product rke2
	coredns := kgn + " : | grep 'hardened-coredns' -A1, "
	etcd := kgn + " : | grep 'hardened-etcd' -A1, "
	cniPlugins := "sudo /var/lib/rancher/rke2/bin/crictl -r unix:///run/k3s/containerd/containerd.sock images : | grep 'cni-plugins' , "
	description := "Verifies bump versions for several components on rke2:\n1-coredns" +
		"\n2-metrics Server\n3-etcd\n4-containerd\n5-runc\n6-crictl\n7-ingress Controller"
	chartsDescription := "Verifies charts versions for several components on rke2:\n1-coredns Charts" +
		"\n2-ingress Controller Charts\n3-metrics Server Charts\n4-runtime Classes Charts" +
		"\n5-snapshot Controller Charts\n6-snapshot Validation Webhook Charts" +
		"\n7-traefik Charts\n8-harvester Cloud Provider Charts\n9-harvester Csi Driver Charts" +
		"\n10-vSphere Cpi Charts\n11-vSphere Csi Charts"

	ingressToken := "nginx-ingress-controller"
	if entrypoint.IsRKE2At(cluster.Config.Version, 1, 36) &&
		entrypoint.ExtractIngressController(cluster.Config.ServerFlags) != "nginx" {
		ingressToken = "traefik"
	}
	ingressController := kgn + " : | grep '" + ingressToken + "' -A1"

	componentsCmd := coredns + metricsServer + etcd + containerd + runc + crictl + ingressController
	chartsCmd := corednsCharts + ingressControllerCharts + metricsCharts + runtimeClasses +
		snapshotController + snapshotValidation + traefikCharts + harvesterCloud + harvesterCsi +
		vSphereCpi + vSphereCsi

	// test decription and cmds updated based on product k3s
	if cluster.Config.Product == "k3s" {
		crictl = "sudo /usr/local/bin/crictl -v, "
		cniPlugins = "sudo /var/lib/rancher/k3s/data/current/bin/cni, "
		coredns = kgn + " : | grep 'mirrored-coredns' -A1, "
		etcd = "sudo journalctl -u k3s | grep etcd-version, "
		description = "Verifies bump versions for several components on k3s:\n1-coredns" +
			"\n2-metrics Server\n3-etcd\n4-cni Plugins\n5-containerd\n6-runc\n7-crictl\n8-traefik\n9-local path provisioner\n10-klipper LB"

		componentsCmd = coredns + metricsServer + etcd + cniPlugins + containerd + runc + crictl + traefik + localPath + klipperLB
	}

	expectedValue := TestMap.ExpectedValue
	expectedValueUpgrade := TestMap.ExpectedValueUpgrade
	if cluster.Config.Product == "rke2" {
		expectedValue = replaceLastValue(expectedValue, ingressToken)
		expectedValueUpgrade = replaceLastValue(expectedValueUpgrade, ingressToken)
	}

	It(description, func() {
		Template(cluster, TestTemplate{
			TestCombination: &RunCmd{
				Run: []TestMapConfig{
					{
						Cmd:                  componentsCmd,
						ExpectedValue:        expectedValue,
						ExpectedValueUpgrade: expectedValueUpgrade,
					},
				},
			},
			InstallMode: ServiceFlag.InstallMode.String(),
			Description: ServiceFlag.TestTemplateConfig.Description,
		})
	})

	if cluster.Config.Product == "rke2" {
		It(chartsDescription, func() {
			Template(cluster, TestTemplate{
				TestCombination: &RunCmd{
					Run: []TestMapConfig{
						{
							Cmd:                  chartsCmd,
							ExpectedValue:        TestMap.ExpectedChartsValue,
							ExpectedValueUpgrade: TestMap.ExpectedChartsValueUpgrade,
						},
					},
				},
				InstallMode: ServiceFlag.InstallMode.String(),
				Description: ServiceFlag.TestTemplateConfig.Description,
			})
		})
	}

	It("Verifies dns access", func() {
		testcase.TestDNSAccess(true, true)
	})

	It("Verifies ClusterIP Service", func() {
		testcase.TestServiceClusterIP(true, true)
	})

	It("Verifies NodePort Service", func() {
		testcase.TestServiceNodePort(true, true)
	})

	It("Verifies Ingress", func() {
		testcase.TestIngress(cluster, true, true)
	})

	if cluster.Config.Product == "k3s" {
		It("Verifies Local Path Provisioner storage", func() {
			testcase.TestLocalPathProvisionerStorage(cluster, true, true)
		})

		It("Verifies LoadBalancer Service", func() {
			testcase.TestServiceLoadBalancer(true, true)
		})
	}

	It("Verifies top node and pods", func() {
		TestMap.Cmd = "kubectl top node : | grep 'CPU(cores)' -A1, kubectl top pods -A : | grep 'CPU(cores)' -A1"
		TestMap.ExpectedValue = "CPU,MEMORY"
		TestMap.ExpectedValueUpgrade = "CPU,MEMORY"
		Template(cluster, TestTemplate{
			TestCombination: &RunCmd{
				Run: []TestMapConfig{
					{
						Cmd:                  TestMap.Cmd,
						ExpectedValue:        TestMap.ExpectedValue,
						ExpectedValueUpgrade: TestMap.ExpectedValueUpgrade,
					},
				},
			},
		})
	})
})

var _ = AfterEach(func() {
	if CurrentSpecReport().Failed() {
		fmt.Printf("\nFAILED! %s\n\n", CurrentSpecReport().FullText())
	} else {
		fmt.Printf("\nPASSED! %s\n\n", CurrentSpecReport().FullText())
	}
})
