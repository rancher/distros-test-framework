package qainfra

import (
	"fmt"
	"strings"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"
)

// validateInstallMethod rejects INSTALL_METHOD=rpm for rke2 on a Debian-family NODE_OS: the rke2
// installer then fails with "rpm: not found" in the ansible step, after the nodes are already built.
func validateInstallMethod(cfg *driver.InfraConfig) error {
	method := strings.ToLower(resources.NormalizeString(cfg.Cluster.Config.InstallMethod))
	nodeOS := strings.ToLower(cfg.NodeOS)
	if !strings.EqualFold(cfg.Product, "rke2") || method != "rpm" {
		return nil
	}
	if strings.Contains(nodeOS, "ubuntu") || strings.Contains(nodeOS, "debian") {
		return fmt.Errorf("INSTALL_METHOD=rpm cannot install rke2 on NODE_OS=%q (no rpm on Debian-family "+
			"systems): leave INSTALL_METHOD empty for the installer default, or set it to tar", cfg.NodeOS)
	}

	return nil
}
