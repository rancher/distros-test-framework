package rancherday1

import (
	"fmt"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/ginkgo/v2/types"
)

// Spec names; qaseCaseSets (rancherday1_suite_test.go) groups them into Qase cases.
const (
	specStartUp        = "Start Up with no issues"
	specNodes          = "Validate Nodes"
	specPods           = "Validate Pods"
	specCertManager    = "Deploys cert-manager"
	specRancher        = "Deploys rancher manager"
	specConnect        = "Connects to the Rancher API and UI"
	specReboot         = "Reboots the host cluster nodes and Rancher comes back"
	specKDMSource      = "Checks the KDM PR targets the Rancher line's branch and lists both versions"
	specLoadKDM        = "Loads the KDM data.json under test"
	specCreateDropdown = "Lists the version under test in the create-cluster dropdown"
	specProvision      = "Provisions a custom cluster"
	specSnapshot       = "Takes an etcd snapshot of the custom cluster"
	specRestore        = "Restores the etcd snapshot on the custom cluster"
	specImport         = "Imports a standalone cluster on the previous release"
	specImportDropdown = "Lists the version under test in the imported cluster's edit dropdown"
	specUpgrade        = "Upgrades the imported cluster to the version under test"
)

// perVersionSpecs run once per entry of VERSIONS, named with forVersion; the others run once.
var perVersionSpecs = map[string]bool{
	specCreateDropdown: true, specProvision: true, specSnapshot: true, specRestore: true,
	specImport: true, specImportDropdown: true, specUpgrade: true,
}

func forVersion(spec, version string) string { return spec + " for " + version }

// rancherDeployed gates the day-1 specs: without a running Rancher they can only time out.
var rancherDeployed bool

// ContinueOnFailure keeps independent steps (e.g. import) running; dependent steps Skip on missing prerequisites.
var _ = Describe("Test Rancher Day-1 Operations:", Ordered, ContinueOnFailure, func() {
	It(specStartUp, func() {
		testcase.TestBuildCluster(cluster)
	})

	It(specNodes, func() {
		testcase.TestNodeStatus(cluster, assert.NodeAssertReadyStatus(), nil)
	})

	It(specPods, func() {
		testcase.TestPodStatus(cluster, assert.PodAssertRestart(), assert.PodAssertReady())
	})

	It(specCertManager, func() {
		testcase.TestDeployCertManager(cluster, flags.CertManager.Version)
	})

	It(specRancher, func() {
		testcase.TestDeployRancher(cluster, flags)
		rancherDeployed = true
	})

	It(specConnect, func() {
		if !rancherDeployed {
			Skip("rancher manager was not deployed")
		}
		day1.ConnectRancher()
	})

	It(specKDMSource, func() {
		day1.CheckKDMSource()
	})

	It(specLoadKDM, func() { day1.LoadKDM() })

	// One spec per version and step. The first version's spec starts the step for every version, and the
	// others wait for their own cluster, so the versions run side by side in Rancher.
	perVersion := func(spec string, run func(i int)) {
		for i, t := range day1Targets {
			It(forVersion(spec, t.Version), func() { run(i) })
		}
	}
	perVersion(specCreateDropdown, day1.CheckCreateDropdown)
	perVersion(specProvision, day1.ProvisionCustom)
	perVersion(specSnapshot, day1.SnapshotCustom)
	perVersion(specRestore, day1.RestoreCustom)
	perVersion(specImport, day1.ImportStandalone)
	perVersion(specImportDropdown, day1.CheckImportUpgradeDropdown)
	perVersion(specUpgrade, day1.UpgradeImported)

	// Last, so the reboot meets a settled Rancher and also checks the downstream clusters reconnect.
	It(specReboot, func() { day1.RebootHost() })
})

var _ = AfterEach(func() {
	report := CurrentSpecReport()
	switch {
	case report.Failed():
		fmt.Printf("\nFAILED! %s\n\n", report.FullText())
		day1.CollectDebug(report.LeafNodeText, report.Failure.Message+"\n"+report.Failure.Location.String())
	case report.State == types.SpecStateSkipped:
		fmt.Printf("\nSKIPPED! %s\n\n", report.FullText())
	default:
		fmt.Printf("\nPASSED! %s\n\n", report.FullText())
	}
})
