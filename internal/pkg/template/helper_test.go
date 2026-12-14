package template

import (
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func TestVersionBumpCallbackNames(t *testing.T) {
	cluster := &driver.Cluster{}
	for _, name := range []string{"TestDnsAccess", "TestDNSAccess", "TestSelinuxEnabled", "TestSelinuxEnforcement"} {
		t.Run(name, func(t *testing.T) {
			names := []string{"TestIngress", " " + name}
			if err := ValidateTestCaseNames(names); err != nil {
				t.Fatal(err)
			}

			callbacks, err := AddTestCases(cluster, names)
			if err != nil {
				t.Fatal(err)
			}

			if len(callbacks) != len(names) || callbacks[1] == nil {
				t.Fatalf("missing callback for %s", name)
			}
		})
	}
}

func TestVersionBumpRejectsUnknownName(t *testing.T) {
	t.Setenv("TEST_CASE", "TestIngress")
	names := []string{"TestIngress", " TestUnknown "}
	if err := ValidateTestCaseNames(names); err == nil || !strings.Contains(err.Error(), "TestUnknown") {
		t.Fatalf("expected preflight to reject the unknown CLI name, got %v", err)
	}

	callbacks, err := AddTestCases(&driver.Cluster{}, names)
	if len(callbacks) != 0 || err == nil || !strings.Contains(err.Error(), "TestUnknown") {
		t.Fatalf("expected the unknown name and no callbacks, got %d callbacks and %v", len(callbacks), err)
	}
}

func TestVersionBumpWithoutCallbacks(t *testing.T) {
	if err := ValidateTestCaseNames(nil); err != nil {
		t.Fatal(err)
	}

	callbacks, err := AddTestCases(&driver.Cluster{}, nil)
	if err != nil || len(callbacks) != 0 {
		t.Fatalf("command-only run got %d callbacks and %v", len(callbacks), err)
	}
}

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
