package testcase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func ingressKubectl(t *testing.T, ips, services string) {
	t.Helper()

	dir := t.TempDir()
	const script = `#!/bin/sh
case "$*" in
  "get ingress test-ingress -n test-ingress "*|"get ingress dualstack-ingress -n default "*)
    printf '%s' "$INGRESS_IPS" ;;
  "get services -n kube-system "*) printf '%s' "$SERVICE_IPS" ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir)
	t.Setenv("INGRESS_IPS", ips)
	t.Setenv("SERVICE_IPS", services)
}

func TestIngressProbeTargets(t *testing.T) {
	const server, bastion = "192.0.2.10", "192.0.2.11"
	cluster := &driver.Cluster{ServerIPs: []string{"<none>", "", "invalid", server}}
	cluster.Bastion.PublicIPv4Addr = bastion
	single := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}
	dual := ingressProbe{
		namespace: "default", name: "dualstack-ingress", host: "test1.com", expected: "dualstack-ing-ds", dualStack: true,
	}

	for _, tc := range []struct {
		name             string
		probe            ingressProbe
		ips, services    string
		sources, targets []string
	}{
		{"Traefik", single, "10.43.1.2", "", []string{server}, []string{"10.43.1.2:80"}},
		{
			"dual-stack", dual, "10.43.1.2 fd00::2", "10.43.1.2 fd00::2",
			[]string{server, server},
			[]string{"10.43.1.2:80", "[fd00::2]:80"},
		},
		{
			"external", dual, "192.0.2.5 2001:db8::1", "10.43.1.2 fd00::2",
			[]string{bastion, bastion},
			[]string{"192.0.2.5:80", "[2001:db8::1]:80"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingressKubectl(t, tc.ips, tc.services)

			calls := 0
			run := func(_ context.Context, cmd, node string) (string, error) {
				if calls >= len(tc.targets) || node != tc.sources[calls] ||
					!strings.Contains(cmd, "http://"+tc.targets[calls]+"/name.html") ||
					!strings.Contains(cmd, "Host: "+tc.probe.host) {
					t.Fatalf("unexpected probe from %s: %s", node, cmd)
				}

				calls++

				return tc.probe.expected + "-pod\n200", nil
			}

			if err := tc.probe.check(t.Context(), cluster, run); err != nil {
				t.Fatal(err)
			}

			if calls != len(tc.targets) {
				t.Fatalf("got %d probes, want %d", calls, len(tc.targets))
			}
		})
	}
}

func TestIngressProbeFailures(t *testing.T) {
	cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}}
	probe := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}

	for _, tc := range []struct {
		name, ips, response, want string
	}{
		{"pending", "  \n", "", "no published IP"},
		{"invalid address", "bad-address", "", "parse ingress IP"},
		{"backend starting", "10.43.0.5", "test-ingress\n503", "HTTP 503"},
		{"wrong backend", "10.43.0.5", "other-pod\n200", "without"},
		{"first address failed", "10.43.0.5 10.43.0.6", "", "SSH failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingressKubectl(t, tc.ips, "")

			run := func(_ context.Context, cmd, _ string) (string, error) {
				if strings.Contains(cmd, "10.43.0.6") {
					return "test-ingress\n200", nil
				}

				if tc.response == "" {
					return "", errors.New("SSH failed")
				}

				return tc.response, nil
			}

			err := probe.check(t.Context(), cluster, run)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestIngressProbeAgentlessServer(t *testing.T) {
	ingressKubectl(t, "10.43.1.2", "")
	probe := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}
	cluster := &driver.Cluster{
		ServerIPs: []string{"192.0.2.10"},
		Config:    driver.Config{ServerFlags: "disable-agent: true # control plane only"},
	}

	run := func(_ context.Context, _, node string) (string, error) {
		if node != "192.0.2.12" {
			t.Fatalf("unexpected SSH target %q", node)
		}

		return "test-ingress-pod\n200", nil
	}

	err := probe.check(t.Context(), cluster, run)
	if err == nil || !strings.Contains(err.Error(), "no cluster node") {
		t.Fatalf("expected a missing node error, got %v", err)
	}

	cluster.AgentIPs = []string{"<none>", "192.0.2.12"}
	if err = probe.check(t.Context(), cluster, run); err != nil {
		t.Fatal(err)
	}
}

func TestIngressProbeMissingBastion(t *testing.T) {
	cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}}
	probe := ingressProbe{
		namespace: "default", name: "dualstack-ingress", host: "test1.com", expected: "dualstack-ing-ds", dualStack: true,
	}
	ingressKubectl(t, "192.0.2.51", "10.43.1.2")

	run := func(_ context.Context, _, node string) (string, error) {
		if node != "192.0.2.10" {
			t.Fatalf("unexpected SSH target %q", node)
		}

		return "dualstack-ing-ds-pod\n200", nil
	}

	err := probe.check(t.Context(), cluster, run)
	if err == nil || !strings.Contains(err.Error(), "bastion") {
		t.Fatalf("expected the external probe to require a bastion, got %v", err)
	}

	t.Setenv("INGRESS_IPS", "10.43.1.2")
	if err = probe.check(t.Context(), cluster, run); err != nil {
		t.Fatal(err)
	}
}
