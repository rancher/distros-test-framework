package template

import (
	"errors"
	"fmt"
	"strings"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	"github.com/rancher/distros-test-framework/internal/pkg/customflag"
	"github.com/rancher/distros-test-framework/internal/pkg/k8s"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"
	"github.com/rancher/distros-test-framework/internal/resources"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func upgradeVersion(cluster *driver.Cluster, version string) error {
	client, err := k8s.AddClient()
	if err != nil {
		return fmt.Errorf("create Kubernetes client: %w", err)
	}

	return testcase.TestUpgradeClusterManual(cluster, client, version)
}

// updateExpectedValue updates the expected values getting the values from flag ExpectedValueUpgrade.
func updateExpectedValue(template TestTemplate) {
	for i := range template.TestCombination.Run {
		template.TestCombination.Run[i].ExpectedValue = template.TestCombination.Run[i].ExpectedValueUpgrade
	}
}

func runVersionCommands(template TestTemplate) error {
	currentVersion, err := currentProductVersion()
	if err != nil {
		return resources.ReturnLogError("failed to get current version: %w", err)
	}

	ips, ipsErr := resources.FetchNodeExternalIPs()
	if ipsErr != nil {
		return resources.ReturnLogError("failed to fetch node external IPs: %w", ipsErr)
	}

	return processTestCombination(ips, currentVersion, &template)
}

type clusterTestCase func(cluster *driver.Cluster, applyWorkload, deleteWorkload bool)

const uninstallPolicy = "TestUninstallPolicy"

// Keep these functions unbound so TestMain can check the names before it creates a cluster.
var versionBumpCases = map[string]clusterTestCase{
	"TestDaemonset":                    workloadOnly(testcase.TestDaemonset),
	"TestDNSAccess":                    workloadOnly(testcase.TestDNSAccess),
	"TestDnsAccess":                    workloadOnly(testcase.TestDNSAccess),
	"TestServiceClusterIP":             workloadOnly(testcase.TestServiceClusterIP),
	"TestServiceNodePort":              workloadOnly(testcase.TestServiceNodePort),
	"TestServiceLoadBalancer":          workloadOnly(testcase.TestServiceLoadBalancer),
	"TestIngress":                      testcase.TestIngress,
	"TestLocalPathProvisionerStorage":  testcase.TestLocalPathProvisionerStorage,
	"TestInternodeConnectivityMixedOS": testcase.TestInternodeConnectivityMixedOS,
	"TestSelinuxEnabled":               clusterOnly(testcase.TestSelinuxEnabled),
	"TestSelinux":                      clusterOnly(testcase.TestSelinux),
	"TestSelinuxSpcT":                  clusterOnly(testcase.TestSelinuxSpcT),
	"TestSelinuxContext":               clusterOnly(testcase.TestSelinuxContext),
	"TestSelinuxEnforcement":           clusterOnly(testcase.TestSelinuxEnforcement),
	"TestCertRotate":                   clusterOnly(testcase.TestCertRotate),
	"TestRestartService":               clusterOnly(testcase.TestRestartService),
	"TestClusterReset":                 clusterOnly(testcase.TestClusterReset),
	"TestSonobuoyMixedOS": func(_ *driver.Cluster, _ bool, deleteWorkload bool) {
		testcase.TestSonobuoyMixedOS(deleteWorkload, "0.57.2")
	},
	uninstallPolicy: func(cluster *driver.Cluster, _, _ bool) {
		testcase.TestUninstallPolicy(cluster, true)
	},
	"TestIngressRoute": func(cluster *driver.Cluster, applyWorkload, deleteWorkload bool) {
		testcase.TestIngressRoute(cluster, applyWorkload, deleteWorkload, "traefik.io/v1alpha1")
	},
	"TestSecretsEncryption": func(cluster *driver.Cluster, _, _ bool) {
		testcase.TestSecretsEncryption(cluster, &customflag.ServiceFlag)
	},
}

func workloadOnly(run testCase) clusterTestCase {
	return func(_ *driver.Cluster, applyWorkload, deleteWorkload bool) {
		run(applyWorkload, deleteWorkload)
	}
}

func clusterOnly(run func(*driver.Cluster)) clusterTestCase {
	return func(cluster *driver.Cluster, _, _ bool) {
		run(cluster)
	}
}

// ValidateTestCaseNames checks the parsed -testCase list against the available callbacks.
func ValidateTestCaseNames(names []string) error {
	return ValidateVersionBump(names, "")
}

// ValidateVersionBump rejects unknown tests and unsafe combinations before cluster setup.
func ValidateVersionBump(names []string, installMode string) error {
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name != "" && versionBumpCases[name] == nil {
			return fmt.Errorf("unknown -testCase %q", name)
		}

		if name == uninstallPolicy && installMode != "" {
			return fmt.Errorf("run %s separately without -installVersionOrCommit to preserve the upgrade target", name)
		}
	}

	return nil
}

// AddTestCases binds the requested callbacks to the initialized cluster in CLI order.
func AddTestCases(cluster *driver.Cluster, names []string) ([]testCase, error) {
	if cluster == nil {
		return nil, errors.New("cannot register version bump test cases before cluster setup")
	}

	if err := ValidateTestCaseNames(names); err != nil {
		return nil, err
	}

	var callbacks []testCase
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}

		run := versionBumpCases[name]
		callbacks = append(callbacks, func(applyWorkload, deleteWorkload bool) {
			run(cluster, applyWorkload, deleteWorkload)
		})
	}

	return callbacks, nil
}

func currentProductVersion() (string, error) {
	_, version, err := resources.Product()
	if err != nil {
		return "", resources.ReturnLogError("failed to get product: %w", err)
	}
	resources.LogLevel("info", "\n\n%v", version)

	return version, nil
}

func ComponentsBumpResults() {
	product, version, err := resources.Product()
	if err != nil {
		return
	}

	var components []string
	for _, result := range assert.Results {
		if product == "rke2" {
			components = []string{
				"flannel", "calico", "ingressController", "coredns", "metricsServer", "etcd",
				"containerd", "runc",
			}
		} else {
			components = []string{
				"flannel", "coredns", "metricsServer", "etcd", "cniPlugins", "traefik", "local-path",
				"containerd", "klipper", "runc",
			}
		}
		for _, component := range components {
			if strings.Contains(result.Command, component) {
				fmt.Printf("\n---------------------\nResults from %s on version: %s\n``` \n%v\n ```\n---------------------"+
					"\n\n\n", component, version, result)
			}
		}
		fmt.Printf("\n---------------------\nResults from %s\n``` \n%v\n ```\n---------------------\n\n\n",
			result.Command, result)
	}
}
