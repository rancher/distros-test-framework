package testcase

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onsi/gomega"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"
)

func TestBuildClusterKeepsKubeconfigOutOfConsole(t *testing.T) {
	const keyData = "c3ludGhldGljLXRlc3Qta2V5"
	const kubeconfig = "apiVersion: v1\nkind: Config\nusers:\n- name: test\n  user:\n    client-key-data: " + keyData + "\n"

	if os.Getenv("DTF_TEST_CLUSTER_CONSOLE") == "1" {
		gomega.RegisterTestingT(t)
		resources.KubeConfigFile = filepath.Join(t.TempDir(), "config")
		writeErr := os.WriteFile(resources.KubeConfigFile, []byte(kubeconfig), 0o600)
		if writeErr != nil {
			t.Fatal(writeErr)
		}

		TestBuildCluster(&driver.Cluster{Status: "cluster created", ServerIPs: []string{"127.0.0.1"}})

		return
	}

	// Capture both output streams, including loggers initialized at process startup.
	testBinary, lookupErr := os.Executable()
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}

	cmd := exec.CommandContext(t.Context(), testBinary, "-test.run=^TestBuildClusterKeepsKubeconfigOutOfConsole$")
	cmd.Env = append(os.Environ(), "DTF_TEST_CLUSTER_CONSOLE=1", "LOG_LEVEL=debug")
	output, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("cluster check failed: %v", runErr)
	}

	console := string(output)
	if !strings.Contains(console, "Server Node IPs:") {
		t.Fatal("cluster diagnostics missing from captured output")
	}

	encodedConfig := base64.StdEncoding.EncodeToString([]byte(kubeconfig))
	if strings.Contains(console, keyData) || strings.Contains(console, encodedConfig) {
		t.Fatal("cluster diagnostics exposed kubeconfig credentials")
	}
}
