package testcase

import (
	"sync"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/aws"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestRebootInstances(cluster *driver.Cluster) {
	if !isAWSCluster(cluster) {
		Skip("reboot instances stops and starts EC2 instances and is only supported on AWS")
	}

	awsDependencies, err := aws.AddClient(cluster)
	Expect(err).NotTo(HaveOccurred())

	// reboot server instances.
	for _, IP := range cluster.ServerIPs {
		serverInstanceID, getErr := awsDependencies.GetInstanceIDByIP(IP)
		Expect(getErr).NotTo(HaveOccurred())
		rebootInstance(awsDependencies, serverInstanceID)
	}

	// reboot agent instances.
	for _, IP := range cluster.AgentIPs {
		agentInstanceID, getErr := awsDependencies.GetInstanceIDByIP(IP)
		Expect(getErr).NotTo(HaveOccurred())
		rebootInstance(awsDependencies, agentInstanceID)
	}

	Expect(resources.WaitForKubeAPIReady(5 * time.Minute)).NotTo(HaveOccurred())
}

// rebootInstance reboots an instance by stopping and starting it.
func rebootInstance(awsDependencies *aws.Client, instanceID string) {
	var wg sync.WaitGroup

	wg.Add(1)
	go func(instanceID string) {
		defer wg.Done()
		defer GinkgoRecover()

		stopErr := awsDependencies.StopInstance(instanceID)
		if stopErr != nil {
			Expect(stopErr).NotTo(HaveOccurred())
		}

		startErr := awsDependencies.StartInstance(instanceID)
		if startErr != nil {
			Expect(startErr).NotTo(HaveOccurred())
		}
	}(instanceID)
	wg.Wait()
}
