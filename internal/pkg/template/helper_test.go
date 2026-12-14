package template

import (
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func TestIngressNeedsInitializedCluster(t *testing.T) {
	names := []string{"TestIngress"}
	if _, err := AddTestCases(nil, names); err == nil {
		t.Fatal("registered TestIngress before cluster setup")
	}

	cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}}
	callbacks, err := AddTestCases(cluster, names)
	if err != nil {
		t.Fatal(err)
	}

	if len(callbacks) != 1 || callbacks[0] == nil {
		t.Fatal("missing TestIngress callback after cluster setup")
	}
}
