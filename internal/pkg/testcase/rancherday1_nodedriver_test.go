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

func TestPoolPrefix(t *testing.T) {
	for v, want := range map[string]string{
		"v1.37.4-rc4+rke2r1": "1374rc4prov", "v1.36.8+k3s1": "1368prov", "v1.35.12-rc3+rke2r1": "13512rc3prov",
	} {
		if got := poolPrefix(v); got != want {
			t.Errorf("poolPrefix(%s) = %q, want %q", v, got, want)
		}
	}
	// The longest machine name Rancher builds must stay a readable hostname, not a hash.
	if n := len("day1-custom-1-35-" + poolPrefix("v1.35.12-rc3+rke2r1") + "-pool3-abcde-fghij"); n > 63 {
		t.Errorf("machine name is %d characters, over the 63 Rancher keeps", n)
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
