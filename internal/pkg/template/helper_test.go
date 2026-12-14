package template

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/customflag"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func TestVersionBumpUninstallPolicy(t *testing.T) {
	names := []string{"TestIngress", " TestUninstallPolicy "}
	for _, target := range []string{"v1.36.1+k3s1", "v1.36.1+rke2r1", strings.Repeat("a", 40)} {
		err := ValidateVersionBump(names, target)
		if err == nil || !strings.Contains(err.Error(), "TestUninstallPolicy") ||
			!strings.Contains(err.Error(), "-installVersionOrCommit") {
			t.Fatalf("expected an uninstall conflict for %q, got %v", target, err)
		}
	}

	if err := ValidateVersionBump(names, ""); err != nil {
		t.Fatalf("uninstall without upgrade: %v", err)
	}

	if err := ValidateVersionBump([]string{"TestRestartService"}, "v1.36.1+k3s1"); err != nil {
		t.Fatalf("upgrade without uninstall: %v", err)
	}
}

func TestVersionBumpCallbackOrder(t *testing.T) {
	upgradeErr := errors.New("upgrade failed")
	for _, tt := range []struct {
		name   string
		target string
		fail   error
		want   []string
	}{
		{"no upgrade", "", nil, []string{"old", "reset", "restart"}},
		{"upgrade", "v1.36.1+k3s1", nil, []string{"old", "reset", "restart", "upgrade", "new", "reset", "restart"}},
		{"failed upgrade", "v1.36.1+k3s1", upgradeErr, []string{"old", "reset", "restart", "upgrade"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			spec := TestTemplate{
				InstallMode: tt.target,
				TestCombination: &RunCmd{Run: []customflag.TestMapConfig{
					{ExpectedValue: "old", ExpectedValueUpgrade: "new"},
				}},
				TestConfig: &TestConfig{TestFunc: []testCase{
					func(bool, bool) { calls = append(calls, "reset") },
					func(bool, bool) { calls = append(calls, "restart") },
				}},
			}

			err := runVersionChecks(spec, func(current TestTemplate) error {
				calls = append(calls, current.TestCombination.Run[0].ExpectedValue)
				return nil
			}, func() error {
				calls = append(calls, "upgrade")
				return tt.fail
			})
			if !errors.Is(err, tt.fail) || !slices.Equal(calls, tt.want) {
				t.Fatalf("calls = %v, error = %v, want %v, %v", calls, err, tt.want, tt.fail)
			}
		})
	}
}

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
