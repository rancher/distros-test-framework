package testcase

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/rancher"
)

// TestOptionalFileCmdRejectsHTTPRedirect runs the real curl command, minus sudo, against a TLS server.
func TestOptionalFileCmdRejectsHTTPRedirect(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("tampered"))
	}))
	defer plain.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, plain.URL+"/file", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer tlsSrv.Close()

	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	if err := os.WriteFile(ca, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(path string) error {
		f := &rancher.OptionalFile{Dest: filepath.Join(dir, "out", "f.yaml"), URL: tlsSrv.URL + path}
		//nolint:gosec // G204: the command under test, built from test-owned paths
		cmd := exec.Command("sh", "-c", strings.ReplaceAll(optionalFileCmd(f), "sudo ", ""))
		cmd.Env = append(os.Environ(), "CURL_CA_BUNDLE="+ca)
		out, err := cmd.CombinedOutput()
		t.Logf("%s: %s", path, out)

		return err
	}
	if err := run("/file"); err != nil {
		t.Fatalf("HTTPS download failed: %v", err)
	}
	if err := run("/redirect"); err == nil {
		t.Fatal("redirect to plain HTTP was followed")
	}
}
