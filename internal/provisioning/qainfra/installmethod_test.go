package qainfra

import (
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func TestValidateInstallMethod(t *testing.T) {
	cases := []struct {
		product, nodeOS, method string
		ok                      bool
	}{
		{"rke2", "ubuntu", "rpm", false}, // build 36: "rpm: not found" on Ubuntu 24.04
		{"rke2", "Ubuntu24", " RPM ", false},
		{"rke2", "debian12", "rpm", false},
		{"rke2", "ubuntu", "", true},
		{"rke2", "ubuntu", "tar", true},
		{"rke2", "sles16", "rpm", true},
		{"rke2", "rhel9", "rpm", true},
		{"k3s", "ubuntu", "rpm", true}, // the k3s playbook doesn't use install_method
	}
	for _, c := range cases {
		cfg := &driver.InfraConfig{
			Product: c.product, NodeOS: c.nodeOS,
			Cluster: &driver.Cluster{Config: driver.Config{InstallMethod: c.method}},
		}
		if err := validateInstallMethod(cfg); (err == nil) != c.ok {
			t.Errorf("validateInstallMethod(%s, %s, %q) err=%v, want ok=%v", c.product, c.nodeOS, c.method, err, c.ok)
		}
	}
}
