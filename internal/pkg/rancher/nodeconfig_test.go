package rancher

import (
	"strings"
	"testing"
)

func TestValidateCNI(t *testing.T) {
	for _, ok := range []struct{ product, cni string }{{"rke2", ""}, {"k3s", ""}, {"rke2", "cilium"}, {"rke2", "multus,canal"}} {
		if err := ValidateCNI(ok.product, ok.cni); err != nil {
			t.Errorf("ValidateCNI(%q, %q) = %v", ok.product, ok.cni, err)
		}
	}
	for _, bad := range []struct{ product, cni string }{{"k3s", "flannel"}, {"rke2", "Cilium"}, {"rke2", "cilium\nprofile: x"}} {
		if ValidateCNI(bad.product, bad.cni) == nil {
			t.Errorf("ValidateCNI(%q, %q) accepted", bad.product, bad.cni)
		}
	}
}

func TestNodeConfig(t *testing.T) {
	// Jenkins passes the createcluster-style blob with literal \n separators.
	flags, err := ParseFlags(`profile: cis\npod-security-admission-config-file: /etc/rancher/rke2/custom-psa.yaml`)
	if err != nil {
		t.Fatal(err)
	}
	if !IsCIS(flags) {
		t.Fatalf("IsCIS(%v) = false", flags)
	}
	cfg, err := NodeConfig(flags, map[string]any{"cni": "cilium", "token": "s3cr3t"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"profile: cis\n", "cni: cilium\n", "token: s3cr3t\n", "custom-psa.yaml\n"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config missing %q:\n%s", want, cfg)
		}
	}

	if _, err = NodeConfig(map[string]any{"cni": "canal"}, map[string]any{"cni": "cilium"}); err == nil {
		t.Error("NodeConfig let flags override a test-owned key")
	}
	if cfg, _ = NodeConfig(map[string]any{}, nil); cfg != "" {
		t.Errorf("empty config = %q", cfg)
	}
	if _, err = ParseFlags("not: [valid"); err == nil {
		t.Error("ParseFlags accepted invalid YAML")
	}
	if empty, _ := ParseFlags(""); IsCIS(empty) {
		t.Error("empty flags are CIS")
	}
}

func TestParseOptionalFiles(t *testing.T) {
	sum := strings.Repeat("a", 64)
	files, err := ParseOptionalFiles("/etc/rancher/rke2/custom-psa.yaml,https://example.com/psa.yaml /etc/x,https://e.com/x," + sum)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Dest != "/etc/rancher/rke2/custom-psa.yaml" || files[0].SHA256 != "" ||
		files[1].URL != "https://e.com/x" || files[1].SHA256 != sum {
		t.Fatalf("files = %+v", files)
	}
	for _, bad := range []string{
		"/etc/x", "etc/x,https://e.com/x", "/etc/../x,https://e.com/x", "/etc/x,http://e.com/x",
		"/etc/x';rm,https://e.com/x", "/etc/x,https://e.com/x,notasum",
	} {
		if _, err = ParseOptionalFiles(bad); err == nil {
			t.Errorf("ParseOptionalFiles(%q) accepted", bad)
		}
	}
}

func TestRedactConfig(t *testing.T) {
	// rancher-system-agent writes 50-rancher.yaml as JSON.
	out, err := RedactConfig(`{"token":"t1","agent-token":"t2","etcd-s3-secret-key":"k","cni":"cilium","profile":"cis"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "t1") || strings.Contains(out, "t2") || strings.Contains(out, ": k\n") ||
		!strings.Contains(out, "cni: cilium") || !strings.Contains(out, "agent-token: <redacted>") {
		t.Fatalf("redacted = %s", out)
	}
	if _, err = RedactConfig("token: [t1"); err == nil {
		t.Error("RedactConfig returned unparseable content")
	}
}
