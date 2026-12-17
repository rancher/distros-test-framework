package testcase

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/rancher"
)

func TestZoneLetter(t *testing.T) {
	for zone, want := range map[string]string{"us-east-2b": "b", "": "a", "us-west-1": "a", "b": "b"} {
		if got := zoneLetter(zone, "us-east-2"); got != want {
			t.Errorf("zoneLetter(%q) = %q, want %q", zone, got, want)
		}
	}
}

func TestNodeDriverClusterName(t *testing.T) {
	for _, c := range [][4]string{
		{"agr1372", "v1.37.4-rc4+rke2r1", "rke2", "agr1372-1374rc4-rke2-prov"},
		{"agr1372", "v1.36.8+k3s1", "k3s", "agr1372-1368-k3s-prov"},
		{"My_Run.1", "v1.35.12-rc3+rke2r1", "rke2", "my-run-1-13512rc3-rke2-prov"},
		{"", "v1.35.12+k3s1", "k3s", "day1-13512-k3s-prov"},
	} {
		if got := nodeDriverClusterName(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("nodeDriverClusterName(%q, %s) = %q, want %q", c[0], c[1], got, c[3])
		}
	}
	// qainfra caps RESOURCE_NAME at 9 characters; the machine name must stay a readable hostname, not a hash.
	name := nodeDriverClusterName("abcdefghi", "v1.35.12-rc3+rke2r1", "rke2") + "-pool3-abcde-fghij"
	if len(name) > 63 {
		t.Errorf("machine name %s is %d characters, over the 63 Rancher keeps", name, len(name))
	}
}

func TestNilKubeIsUnreachable(t *testing.T) {
	var k *kube
	if _, err := k.kubectl(time.Second, "get", "nodes"); err == nil {
		t.Fatal("nil kube ran kubectl")
	}
}

// TestRancherKube checks the kubeconfig is generated once, kept 0600, and passed to a local kubectl.
func TestRancherKube(t *testing.T) {
	var generated atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/clusters/c-m-1" || r.URL.Query().Get("action") != "generateKubeconfig" {
			http.NotFound(w, r)
			return
		}
		generated.Add(1)
		_, _ = w.Write([]byte(`{"config":"apiVersion: v1\n"}`))
	}))
	defer srv.Close()
	api, err := rancher.NewClient(srv.URL,
		string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	if err != nil {
		t.Fatal(err)
	}

	bin := t.TempDir()
	fake := "#!/bin/sh\nfor a in \"$@\"; do printf '[%s]' \"$a\"; done\n"
	if err = os.WriteFile(filepath.Join(bin, "kubectl"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	r := &RancherDay1{api: api, kubeconfigDir: t.TempDir()}
	k := r.rancherKube("day1-custom", "c-m-1")
	file := filepath.Join(r.kubeconfigDir, "day1-custom.yaml")
	for range 2 {
		out, kerr := k.kubectl(10*time.Second, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name} x")
		if kerr != nil {
			t.Fatal(kerr)
		}
		if want := "[--kubeconfig=" + file + "][get][nodes][-o][jsonpath={.items[*].metadata.name} x]"; out != want {
			t.Fatalf("kubectl args = %s, want %s", out, want)
		}
	}
	if n := generated.Load(); n != 1 {
		t.Fatalf("kubeconfig generated %d times, want once", n)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("kubeconfig file mode = %v, %v", info, err)
	}
	if b, _ := os.ReadFile(file); !strings.HasPrefix(string(b), "apiVersion") {
		t.Fatalf("kubeconfig content = %q", b)
	}
}
