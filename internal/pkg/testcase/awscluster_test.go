package testcase

import (
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func TestOptionalAwsClientIsNilOffAWS(t *testing.T) {
	vsphere := &driver.Cluster{}
	if isAWSCluster(vsphere) {
		t.Fatal("cluster without an AWS region must not count as AWS")
	}
	if optionalAwsClient(vsphere) != nil {
		t.Fatal("non-AWS clusters must get a nil client so callers fall back to in-guest actions")
	}

	aws := &driver.Cluster{Aws: driver.AwsConfig{Region: "us-east-2"}}
	if !isAWSCluster(aws) {
		t.Fatal("cluster with an AWS region must count as AWS")
	}
}
