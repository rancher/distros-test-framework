package testcase

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/logger"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"

	"github.com/onsi/gomega"
)

func ingressKubectl(t *testing.T, ips, services string) {
	t.Helper()

	dir := t.TempDir()
	const script = `#!/bin/sh
case "$*" in
  "get ingress test-ingress -n test-ingress "*|"get ingress dualstack-ingress -n default "*)
    if [ -n "$INGRESS_ERROR" ]; then
      echo "$INGRESS_ERROR" >&2
      exit 1
    fi
    if [ -n "$PENDING_MARKER" ] && [ ! -e "$PENDING_MARKER" ]; then
      : > "$PENDING_MARKER"
      INGRESS_IPS=""
    fi
    printf '{"metadata":{"name":"%s","namespace":"%s"},"spec":{%s},' "$3" "$5" "$INGRESS_SPEC"
    printf '"status":{"loadBalancer":{"ingress":[%s' "$INGRESS_HOSTNAME"
    separator=""
    for ip in $INGRESS_IPS; do
      printf '%s{"ip":"%s"}' "$separator" "$ip"
      separator=","
    done
    printf ']}}}' ;;
  "get service rke2-traefik -n kube-system "*)
    [ -n "$TRAEFIK_SERVICE" ] || { echo 'service not found' >&2; exit 1; }
    printf '%s' "$TRAEFIK_SERVICE" ;;
  "get daemonset rke2-traefik -n kube-system "*)
    [ -n "$TRAEFIK_IMAGE" ] || { echo 'daemonset not found' >&2; exit 1; }
    printf '%s' "$TRAEFIK_IMAGE" ;;
  "get services -A "*)
    if [ -n "$SERVICE_ERROR" ]; then
      echo "$SERVICE_ERROR" >&2
      exit 1
    fi
    printf '%s' "$SERVICE_IPS" ;;
  "get services -n kube-system "*) printf '10.43.0.1' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir)
	t.Setenv("INGRESS_IPS", ips)
	t.Setenv("INGRESS_SPEC", "")
	t.Setenv("INGRESS_HOSTNAME", "")
	t.Setenv("INGRESS_ERROR", "")
	t.Setenv("TRAEFIK_SERVICE", "")
	t.Setenv("TRAEFIK_IMAGE", "docker.io/rancher/hardened-traefik:v3.7.20-build20261125")
	t.Setenv("SERVICE_IPS", services)
	t.Setenv("SERVICE_ERROR", "")
	t.Setenv("PENDING_MARKER", "")
}

func dualStackTestProbe() ingressProbe {
	return ingressProbe{
		namespace: "default", name: "dualstack-ingress", host: "test1.com", expected: "dualstack-ing-ds", dualStack: true,
	}
}

func TestIngressProbeTargets(t *testing.T) {
	const server, bastion = "192.0.2.10", "192.0.2.11"
	cluster := &driver.Cluster{ServerIPs: []string{"<none>", "", "invalid", server}}
	cluster.Bastion.PublicIPv4Addr = bastion
	single := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}
	dual := dualStackTestProbe()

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
		{
			"controller outside kube-system", dual, "10.43.1.2 2001:db8::1", "10.43.0.1 10.43.1.2",
			[]string{server, bastion},
			[]string{"10.43.1.2:80", "[2001:db8::1]:80"},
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

func TestIngressProbeIPv6SSHSource(t *testing.T) {
	ingressKubectl(t, "10.43.1.2", "")
	probe := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}
	cluster := &driver.Cluster{ServerIPs: []string{"<none>", "2001:db8::10"}}

	var target string
	err := probe.check(t.Context(), cluster, func(_ context.Context, _, node string) (string, error) {
		target = node

		return "test-ingress-pod\n200", nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if target != "[2001:db8::10]" {
		t.Fatalf("expected bracketed IPv6 SSH target, got %q", target)
	}
}

func TestIngressProbeTraefikService(t *testing.T) {
	const server = "192.0.2.10"
	cluster := &driver.Cluster{ServerIPs: []string{server}, Config: driver.Config{Product: "rke2"}}
	single := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}

	for _, tc := range []struct {
		name                      string
		probe                     ingressProbe
		class, published, service string
		targets                   []string
	}{
		{"empty status", single, "", "", "ClusterIP |10.43.0.5", []string{"10.43.0.5:80"}},
		{"published IP wins", single, "traefik", "192.0.2.12", "ClusterIP |10.43.0.5", []string{"192.0.2.12:80"}},
		{
			"dual stack", dualStackTestProbe(), "rke2-traefik", "", "ClusterIP |10.43.0.5 fd00::5",
			[]string{"10.43.0.5:80", "[fd00::5]:80"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingressKubectl(t, tc.published, "")
			if tc.class != "" {
				t.Setenv("INGRESS_SPEC", `"ingressClassName":"`+tc.class+`"`)
			}
			t.Setenv("TRAEFIK_SERVICE", tc.service)

			calls := 0
			err := tc.probe.check(t.Context(), cluster, func(_ context.Context, cmd, source string) (string, error) {
				if source != server || calls >= len(tc.targets) ||
					!strings.Contains(cmd, "http://"+tc.targets[calls]+"/name.html") {
					t.Fatalf("unexpected probe from %s: %s", source, cmd)
				}

				calls++

				return tc.probe.expected + "-pod\n200", nil
			})
			if err != nil || calls != len(tc.targets) {
				t.Fatalf("got %d probes, want %d, error: %v", calls, len(tc.targets), err)
			}
		})
	}
}

func TestIngressProbeTraefikServiceFailures(t *testing.T) {
	probe := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}
	for _, tc := range []struct {
		name, product, key, value, response, want string
	}{
		{"other product", "k3s", "", "", "", "no published IP"},
		{"other controller", "rke2", "INGRESS_SPEC", `"ingressClassName":"nginx"`, "", "no published IP"},
		{"hostname only", "rke2", "INGRESS_HOSTNAME", `{"hostname":"example.org"}`, "", "no published IP"},
		{"missing ingress", "rke2", "INGRESS_ERROR", "ingress not found", "", "ingress not found"},
		{"missing service", "rke2", "TRAEFIK_SERVICE", "", "", "service not found"},
		{"missing controller", "rke2", "TRAEFIK_IMAGE", "", "", "daemonset not found"},
		{"unknown version", "rke2", "TRAEFIK_IMAGE", "traefik:latest", "", "no published IP"},
		{"new controller", "rke2", "TRAEFIK_IMAGE", "rancher/hardened-traefik:v3.8.1-build20261209", "", "no published IP"},
		{"future controller", "rke2", "TRAEFIK_IMAGE", "traefik:v3.10.0", "", "no published IP"},
		{"headless", "rke2", "TRAEFIK_SERVICE", "ClusterIP |None", "", "no usable ClusterIP"},
		{"empty", "rke2", "TRAEFIK_SERVICE", "ClusterIP", "", "no usable ClusterIP"},
		{"load balancer", "rke2", "TRAEFIK_SERVICE", "LoadBalancer |10.43.0.5", "", "no usable ClusterIP"},
		{"external IP", "rke2", "TRAEFIK_SERVICE", "ClusterIP 192.0.2.30|10.43.0.5", "", "no usable ClusterIP"},
		{"unavailable", "rke2", "", "", "test-ingress\n503", "HTTP 503"},
		{"wrong backend", "rke2", "", "", "other-pod\n200", "HTTP 200 without"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingressKubectl(t, "", "")
			t.Setenv("TRAEFIK_SERVICE", "ClusterIP |10.43.0.5")
			if tc.key != "" {
				t.Setenv(tc.key, tc.value)
			}

			cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}, Config: driver.Config{Product: tc.product}}
			err := probe.check(t.Context(), cluster, func(context.Context, string, string) (string, error) {
				if tc.response == "" {
					t.Fatal("unexpected SSH probe")
				}

				return tc.response, nil
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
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
		{"empty backend", "10.43.0.5", "200", "HTTP 200 without"},
		{"empty not found", "10.43.0.5", "404", "HTTP 404"},
		{"empty unavailable", "10.43.0.5", "503", "HTTP 503"},
		{"missing status", "10.43.0.5", "test-ingress", "no HTTP status"},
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

func TestIngressProbeServiceLookupError(t *testing.T) {
	ingressKubectl(t, "10.43.1.2", "")
	t.Setenv("SERVICE_ERROR", "cannot list services")

	cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}}
	cluster.Bastion.PublicIPv4Addr = "192.0.2.11"
	probe := dualStackTestProbe()

	err := probe.check(t.Context(), cluster, func(context.Context, string, string) (string, error) {
		t.Fatal("attempted SSH after service lookup failed")

		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "cannot list services") {
		t.Fatalf("expected kubectl error, got %v", err)
	}
}

func TestIngressProbeRetriesUntilAllAddressesSucceed(t *testing.T) {
	ingressKubectl(t, "10.43.1.2 fd00::2", "10.43.1.2 fd00::2")
	t.Setenv("PENDING_MARKER", filepath.Join(t.TempDir(), "seen"))
	t.Setenv("LOG_LEVEL", "info")

	var output bytes.Buffer
	log := logger.AddLogger().Logger
	previous := log.Out
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })

	cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}}
	probe := dualStackTestProbe()

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		probe.verify(gomega.NewWithT(t), cluster, func(_ context.Context, cmd, _ string) (string, error) {
			calls++
			if calls == 2 && strings.Contains(cmd, "[fd00::2]") {
				return "503", nil
			}

			return "dualstack-ing-ds-pod\n200", nil
		})

		if elapsed := time.Since(start); calls != 4 || elapsed != 10*time.Second {
			t.Fatalf("expected retries after a pending IP and a 503, got %d requests in %s", calls, elapsed)
		}
	})

	if strings.Count(output.String(), "returned HTTP 200") != 1 {
		t.Fatalf("expected one success log for both addresses, got %s", output.String())
	}
}

func TestIngressProbeWaitsForPublishedIP(t *testing.T) {
	ingressKubectl(t, "10.43.1.2", "")
	t.Setenv("PENDING_MARKER", filepath.Join(t.TempDir(), "seen"))
	t.Setenv("TRAEFIK_SERVICE", "ClusterIP |10.43.0.5")
	t.Setenv("TRAEFIK_IMAGE", "docker.io/rancher/hardened-traefik:v3.8.1-build20261209")
	cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}, Config: driver.Config{Product: "rke2"}}
	probe := ingressProbe{namespace: "test-ingress", name: "test-ingress", host: "foo1.bar.com", expected: "test-ingress"}

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		probe.verify(gomega.NewWithT(t), cluster, func(_ context.Context, cmd, _ string) (string, error) {
			if !strings.Contains(cmd, "10.43.1.2:80") || time.Since(start) != 5*time.Second {
				t.Errorf("probe ran before status was published: %s", cmd)
			}

			return "test-ingress\n200", nil
		})
	})
}

func TestTraefikFallbackVersions(t *testing.T) {
	for image, want := range map[string]bool{
		"registry.example.org:5000/rancher/hardened-traefik:v3.6.16-build20260506": true,
		"hardened-traefik:v3.7.20-build20261125":                                   true,
		"traefik:v3.8.0":                                                           true,
		"traefik:v3.8.1":                                                           false,
		"hardened-traefik:v3.8.1-build20261209":                                    false,
		"traefik:v3.10.0":                                                          false,
		"traefik:v4.0.0":                                                           false,
		"registry.example.org:5000/hardened-traefik@sha256:abcd":                   false,
		"nginx:v3.7.20":                                                            false,
	} {
		if got := needsTraefikFallback(image); got != want {
			t.Errorf("needsTraefikFallback(%q) = %t, want %t", image, got, want)
		}
	}
}

func TestIngressProbeBastionParseError(t *testing.T) {
	cluster := &driver.Cluster{}
	cluster.Bastion.PublicIPv4Addr = "bad-ip"
	_, err := ingressSource(cluster, true)
	if errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "BASTION_IP") {
		t.Fatalf("need the parse error and the field name, got %v", err)
	}
}

func TestIngressProbeDeadlines(t *testing.T) {
	ingressKubectl(t, "10.43.1.2", "")
	cluster := &driver.Cluster{ServerIPs: []string{"192.0.2.10"}}
	cluster.Bastion.PublicIPv4Addr = "192.0.2.11"
	for _, tc := range []struct {
		dual    bool
		timeout time.Duration
		calls   int
	}{
		{false, 420 * time.Second, 12},
		{true, 120 * time.Second, 4},
	} {
		probe := dualStackTestProbe()
		probe.dualStack = tc.dual
		synctest.Test(t, func(t *testing.T) {
			var failure string
			g := gomega.NewGomega(func(message string, _ ...int) { failure = message })
			start := time.Now()
			calls := 0
			probe.verify(g, cluster, func(ctx context.Context, _, _ string) (string, error) {
				calls++
				if calls > tc.calls {
					t.Fatal("continued probing after the overall deadline")
				}

				<-ctx.Done()
				if calls == 1 && time.Since(start) != 30*time.Second {
					t.Fatalf("first attempt canceled after %s", time.Since(start))
				}

				return "", ctx.Err()
			})

			if elapsed := time.Since(start); elapsed != tc.timeout || calls != tc.calls ||
				!strings.Contains(failure, "context deadline exceeded") {
				t.Fatalf("expected timeout at %s, got %d attempts in %s with %q", tc.timeout, calls, elapsed, failure)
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
	probe := dualStackTestProbe()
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
