//go:build flannel

package versionbump

import (
	"fmt"

	. "github.com/onsi/ginkgo/v2"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	. "github.com/rancher/distros-test-framework/internal/pkg/customflag"
	. "github.com/rancher/distros-test-framework/internal/pkg/template"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"
)

const (
	flannelChartCmd = "sudo cat /var/lib/rancher/rke2/data/*/charts/* | grep 'rke2-flannel' "
)

var _ = Describe("Flannel Version bump:", func() {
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

	It("Test flannel version bump", func() {
		flannelCommand := "kubectl get node -o yaml : | grep 'hardened-flannel' -A1 "
		if cluster.Config.Product == "k3s" {
			flannelCommand = "sudo /var/lib/rancher/k3s/data/current/bin/flannel"
		}

		Template(cluster, TestTemplate{
			TestCombination: &RunCmd{
				Run: []TestMapConfig{
					{
						Cmd:                  flannelCommand,
						ExpectedValue:        TestMap.ExpectedValue,
						ExpectedValueUpgrade: TestMap.ExpectedValueUpgrade,
					},
				},
			},
			InstallMode: ServiceFlag.InstallMode.String(),
		})
	})

	if cluster.Config.Product == "rke2" {
		It("Test flannel charts version", func() {
			Template(cluster, TestTemplate{
				TestCombination: &RunCmd{
					Run: []TestMapConfig{
						{
							Cmd:                  flannelChartCmd,
							ExpectedValue:        TestMap.ExpectedChartsValue,
							ExpectedValueUpgrade: TestMap.ExpectedChartsValueUpgrade,
						},
					},
				},
				InstallMode: ServiceFlag.InstallMode.String(),
			})
		})
	}

	It("Verifies ClusterIP Service", func() {
		testcase.TestServiceClusterIP(true, true)
	})

	It("Verifies NodePort Service", func() {
		testcase.TestServiceNodePort(true, true)
	})

	It("Verifies Ingress", func() {
		testcase.TestIngress(cluster, true, true)
	})
})

var _ = AfterEach(func() {
	if CurrentSpecReport().Failed() {
		fmt.Printf("\nFAILED! %s\n\n", CurrentSpecReport().FullText())
	} else {
		fmt.Printf("\nPASSED! %s\n\n", CurrentSpecReport().FullText())
	}
})
