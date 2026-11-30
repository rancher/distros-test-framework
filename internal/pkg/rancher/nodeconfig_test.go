package rancher

import (
	"strings"
	"testing"
)

func TestValidateCNI(t *testing.T) {
	type pc struct{ product, cni string }
	for _, ok := range []pc{{"rke2", ""}, {"k3s", ""}, {"rke2", "cilium"}, {"rke2", "multus,canal"}} {
		if err := ValidateCNI(ok.product, ok.cni); err != nil {
			t.Errorf("ValidateCNI(%q, %q) = %v", ok.product, ok.cni, err)
		}
	}
	for _, bad := range []pc{{"k3s", "flannel"}, {"rke2", "Cilium"}, {"rke2", "cilium\nprofile: x"}} {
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
	psa := "/etc/rancher/rke2/custom-psa.yaml,https://example.com/psa.yaml"
	files, err := ParseOptionalFiles(psa + " /etc/x,https://e.com/x," + sum)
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

func TestResolveCNI(t *testing.T) {
	var rel Release
	rel.Version = "v1.35.10+rke2r1"
	rel.ServerArgs.CNI.Default = "calico"
	rel.ServerArgs.CNI.Options = []string{"canal", "cilium", "calico", "multus,canal"}

	for _, tc := range []struct{ cni, def, want string }{
		{"", rel.ServerArgs.CNI.Default, "calico"}, // what the dashboard preselects
		{"cilium", "calico", "cilium"},
		{"", "canal", "canal"},
		{"multus,canal", "", "multus,canal"},
	} {
		if got, err := ResolveCNI(&rel, tc.cni, tc.def); err != nil || got != tc.want {
			t.Errorf("ResolveCNI(%q, %q) = %q, %v; want %q", tc.cni, tc.def, got, err, tc.want)
		}
	}
	if _, err := ResolveCNI(&rel, "flannel", ""); err == nil {
		t.Error("ResolveCNI accepted a cni KDM does not offer")
	}
	if _, err := ResolveCNI(&Release{}, "", ""); err == nil {
		t.Error("ResolveCNI accepted no cni and no default")
	}
}

func TestFlagsCNI(t *testing.T) {
	for raw, want := range map[string]string{
		`cni: cilium`: "cilium", "cni:\n- multus\n- canal": "multus,canal", `profile: cis`: "",
	} {
		flags, err := ParseFlags(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := FlagsCNI(flags); got != want {
			t.Errorf("FlagsCNI(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestCheckCNICharts(t *testing.T) {
	base := []string{"rke2-coredns", "rke2-metrics-server"}
	ok := map[string][]string{
		"canal":        append([]string{"rke2-canal"}, base...),
		"calico":       append([]string{"rke2-calico", "rke2-calico-crd"}, base...),
		"multus,canal": append([]string{"rke2-multus", "rke2-canal"}, base...),
	}
	for cni, charts := range ok {
		if err := CheckCNICharts(cni, charts); err != nil {
			t.Errorf("CheckCNICharts(%q): %v", cni, err)
		}
	}
	if CheckCNICharts("cilium", ok["canal"]) == nil {
		t.Error("cilium accepted on a canal cluster")
	}
	if CheckCNICharts("canal", ok["multus,canal"]) == nil {
		t.Error("canal accepted with an extra multus chart")
	}
}
