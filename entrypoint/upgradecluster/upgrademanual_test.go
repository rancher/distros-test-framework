//go:build upgrademanual

package upgradecluster

import (
	"fmt"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	"github.com/rancher/distros-test-framework/internal/pkg/customflag"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Test:", func() {
	It("Start Up with no issues", func() {
		testcase.TestBuildCluster(cluster)
	})

	It("Validate Node", func() {
		testcase.TestNodeStatus(
			cluster,
			assert.NodeAssertReadyStatus(),
			nil,
		)
	})

	It("Validate Pod", func() {
		testcase.TestPodStatus(
			cluster,
			assert.PodAssertRestart(),
			assert.PodAssertReady())
	})

	It("Validate Metrics Server pre-upgrade", func() {
		testcase.TestNodeMetricsServer(true, true)
	})

	It("Verifies ClusterIP Service pre-upgrade", func() {
		testcase.TestServiceClusterIP(true, false)
	})

	It("Verifies NodePort Service pre-upgrade", func() {
		testcase.TestServiceNodePort(true, false)
	})

	It("Verifies Ingress pre-upgrade", func() {
		testcase.TestIngress(cluster, true, false)
	})

	It("Verifies Daemonset pre-upgrade", func() {
		testcase.TestDaemonset(true, false)
	})

	It("Verifies dns access pre-upgrade", func() {
		testcase.TestDNSAccess(true, false)
	})

	if cluster.Config.Product == "k3s" {
		It("Verifies LoadBalancer Service pre-upgrade", func() {
			testcase.TestServiceLoadBalancer(true, false)
		})

		It("Verifies Local Path Provisioner storage pre-upgrade", func() {
			testcase.TestLocalPathProvisionerStorage(cluster, true, false)
		})

		It("Verifies Traefik IngressRoute using new GKV pre-upgrade", func() {
			testcase.TestIngressRoute(cluster, true, false, "traefik.io/v1alpha1")
		})
	}

	It("Upgrade Manual", func() {
		upgradeErr := testcase.TestUpgradeClusterManual(cluster, k8sClient, flags.InstallMode.String())
		Expect(upgradeErr).To(BeNil(), "Error upgrading cluster: %v", upgradeErr)
	})

	It("Checks Node Status after upgrade and validate version", func() {
		testcase.TestNodeStatus(
			cluster,
			assert.NodeAssertReadyStatus(),
			assert.NodeAssertVersionTypeUpgrade(&customflag.ServiceFlag),
		)
	})

	It("Checks Pod Status after upgrade", func() {
		testcase.TestPodStatus(
			cluster,
			assert.PodAssertRestart(),
			assert.PodAssertReady())
	})

	It("Validate Metrics Server after upgrade", func() {
		testcase.TestNodeMetricsServer(true, true)
	})

	It("Verifies ClusterIP Service after upgrade", func() {
		testcase.TestServiceClusterIP(false, true)
	})

	It("Verifies NodePort Service after upgrade", func() {
		testcase.TestServiceNodePort(false, true)
	})

	It("Verifies Ingress after upgrade", func() {
		testcase.TestIngress(cluster, false, true)
	})

	It("Verifies Daemonset after upgrade", func() {
		testcase.TestDaemonset(false, true)
	})

	It("Verifies dns access after upgrade", func() {
		testcase.TestDNSAccess(false, true)
	})

	if cluster.Config.Product == "k3s" {
		It("Verifies LoadBalancer Service after upgrade", func() {
			testcase.TestServiceLoadBalancer(false, true)
		})

		It("Verifies Local Path Provisioner storage after upgrade", func() {
			testcase.TestLocalPathProvisionerStorage(cluster, false, false)
		})

		It("Verifies Traefik IngressRoute after upgrade using new GKV", func() {
			testcase.TestIngressRoute(cluster, false, true, "traefik.io/v1alpha1")
		})
	}
	if customflag.ServiceFlag.SelinuxTest {
		resources.LogLevel("info", "Running selinux tests post upgrade")

		It("Validate selinux is enabled", func() {
			testcase.TestSelinuxEnabled(cluster)
		})

		It("Validate container, server and selinux version", func() {
			testcase.TestSelinux(cluster)
		})

		It("Validate container security", func() {
			testcase.TestSelinuxSpcT(cluster)
		})

		It("Validate context", func() {
			testcase.TestSelinuxContext(cluster)
		})

		It("Validate selinux enforcement, policy modules and process domains", func() {
			testcase.TestSelinuxEnforcement(cluster)
		})
	}
})

var _ = AfterEach(func() {
	if CurrentSpecReport().Failed() {
		fmt.Printf("\nFAILED! %s\n\n", CurrentSpecReport().FullText())
	} else {
		fmt.Printf("\nPASSED! %s\n\n", CurrentSpecReport().FullText())
	}
})
