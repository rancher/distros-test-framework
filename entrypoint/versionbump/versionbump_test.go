//go:build versionbump

package versionbump

import (
	"fmt"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	. "github.com/rancher/distros-test-framework/internal/pkg/customflag"
	. "github.com/rancher/distros-test-framework/internal/pkg/template"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Version Bump Template Upgrade:", func() {
	It("Start Up with no issues", func() {
		testcase.TestBuildCluster(cluster)
	})

	It("Validate Nodes", func() {
		testcase.TestNodeStatus(
			cluster,
			assert.NodeAssertReadyStatus(),
			nil)
	})

	It("Validate Pods", func() {
		testcase.TestPodStatus(
			cluster,
			assert.PodAssertRestart(),
			assert.PodAssertReady())
	})

	It("Test Bump version", func() {
		// Bind callbacks here, after TestMain has initialized the cluster.
		testFuncs, bindErr := AddTestCases(cluster, ServiceFlag.TestTemplateConfig.TestFuncNames)
		Expect(bindErr).NotTo(HaveOccurred(), "register version bump test cases")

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
			InstallMode: ServiceFlag.InstallMode.String(),
			TestConfig: &TestConfig{
				TestFunc:       testFuncs,
				ApplyWorkload:  ServiceFlag.TestTemplateConfig.ApplyWorkload,
				DeleteWorkload: ServiceFlag.TestTemplateConfig.DeleteWorkload,
				WorkloadName:   ServiceFlag.TestTemplateConfig.WorkloadName,
			},
			Description: ServiceFlag.TestTemplateConfig.Description,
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
