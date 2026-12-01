package rancherday1

import (
	"fmt"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/ginkgo/v2/types"
)

// Spec names; qaseCases (rancherday1_suite_test.go) groups them into Qase cases.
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

	It(specCreateDropdown, func() { day1.CheckCreateDropdown() })

	It(specProvision, func() { day1.ProvisionCustom() })

	It(specSnapshot, func() { day1.SnapshotCustom() })

	It(specRestore, func() { day1.RestoreCustom() })

	It(specImport, func() { day1.ImportStandalone() })

	It(specImportDropdown, func() {
		day1.CheckImportUpgradeDropdown()
	})

	It(specUpgrade, func() { day1.UpgradeImported() })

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
