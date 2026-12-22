package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const dropdownPage = `<html><body>
<div data-testid="clusterBasics__kubernetesVersions"
     onclick="document.getElementById('m').style.display='block'">Kubernetes Version</div>
<ul id="m" class="vs__dropdown-menu" style="display:none">
  <li>v1.37.2+k3s1</li><li>v1.37.3-rc1+k3s1</li>
</ul>
<script>console.log(document.cookie.includes('R_SESS') ? 'cookie visible' : 'cookie httpOnly')</script>
</body></html>`

// twoSelectsPage mimics the create form: an open version menu covers the Container Network field
// below it, clicking an option selects it and closes the menu, and blurring the search closes it too.
const twoSelectsPage = `<html><body style="margin:0">
<div data-testid="clusterBasics__kubernetesVersions" style="height:40px;width:500px">
Kubernetes Version <span>v1</span><input></div>
<div style="height:10px"></div>
<div data-testid="cluster-rke2-cni-select" style="height:40px;width:500px">Container Network <span>calico</span><input></div>
<script>
function attach(id, items) {
  const el = document.querySelector('[data-testid="' + id + '"]');
  const input = el.querySelector('input');
  el.addEventListener('click', () => {
    if (document.getElementById(id + '-menu')) return;
    const ul = document.createElement('ul');
    ul.id = id + '-menu'; ul.className = 'vs__dropdown-menu';
    ul.style.cssText = 'position:absolute;left:0;margin:0;padding:0;width:600px;background:#fff;top:' +
      (el.offsetTop + el.offsetHeight) + 'px';
    for (const t of items) {
      const li = document.createElement('li');
      li.innerText = t; li.style.cssText = 'height:40px;list-style:none';
      li.addEventListener('mousedown', ev => ev.preventDefault());
      li.addEventListener('click', () => { el.querySelector('span').innerText = t; ul.remove(); });
      ul.appendChild(li);
    }
    document.body.appendChild(ul);
    input.focus();
  });
  input.addEventListener('blur', () => { const m = document.getElementById(id + '-menu'); if (m) m.remove(); });
}
attach('clusterBasics__kubernetesVersions', ['v1.37.3-rc2+rke2r1', 'v1.36.7-rc2+rke2r1', 'v1.35.11-rc2+rke2r1']);
attach('cluster-rke2-cni-select', ['canal', 'cilium', 'calico']);
</script></body></html>`

// welcomeOverlay mimics Rancher Prime 2.16's first-load popup: it appears late and covers the page.
func welcomeOverlay(closable bool) string {
	closeButton := ""
	if closable {
		closeButton = `<button aria-label="Close" onclick="document.getElementById('w').remove()">x</button>`
	}

	return `<div id="w" role="dialog" style="display:none;position:fixed;inset:0;background:#fff;z-index:9">
<h2>Welcome to Rancher Prime</h2>` + closeButton + `</div>
<script>setTimeout(() => { document.getElementById('w').style.display = 'block'; }, 1500)</script></body>`
}

func requireChrome(t *testing.T) {
	t.Helper()
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "headless-shell"} {
		if _, err := exec.LookPath(name); err == nil {
			return
		}
	}
	if _, err := os.Stat("/Applications/Google Chrome.app"); err == nil {
		return
	}
	t.Skip("no Chrome/Chromium installed")
}

func testServer(t *testing.T) (srv *httptest.Server, spki string, gotCookie *string) {
	t.Helper()
	gotCookie = new(string)
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("R_SESS"); err == nil {
			*gotCookie = c.Value
		}
		switch r.URL.Path {
		case "/reloads":
			// Reloads once mid-wait and only then shows the text, like the dashboard's load-time redirect.
			_, _ = w.Write([]byte(`<html><body><div id="t"></div><script>
if (!sessionStorage.getItem('r')) { sessionStorage.setItem('r', '1'); setTimeout(() => location.reload(), 300); }
else { setTimeout(() => { document.getElementById('t').innerText = 'Kubernetes Version'; }, 1500); }
</script></body></html>`))
		case "/welcome":
			_, _ = w.Write([]byte(strings.Replace(dropdownPage, "</body>", welcomeOverlay(true), 1)))
		case "/welcome-stuck":
			_, _ = w.Write([]byte(strings.Replace(dropdownPage, "</body>", welcomeOverlay(false), 1)))
		case "/error-once":
			// The first load is the dashboard's error page, like a tab opened while Rancher restarts.
			_, _ = w.Write([]byte(`<html><body><div id="t"></div><script>
const n = Number(sessionStorage.getItem('e') || 0) + 1; sessionStorage.setItem('e', n);
document.getElementById('t').innerText = n === 1 ? 'HTTP Error 404:\n{"data":""}\nHome' : 'Clusters local';
</script></body></html>`))
		case "/stall-once":
			// The first load stays a half-rendered shell with no error, as in archive 20 after the reboot.
			_, _ = w.Write([]byte(`<html><body><div id="t"></div><script>
const n = Number(sessionStorage.getItem('s') || 0) + 1; sessionStorage.setItem('s', n);
document.getElementById('t').innerText = n === 1 ? 'Cloud Credentials Providers' : 'Clusters local';
</script></body></html>`))
		case "/error-always":
			_, _ = w.Write([]byte(`<html><body>HTTP Error 404:<br>{"data":""}<br>Home</body></html>`))
		case "/loads":
			_, _ = w.Write([]byte(`<html><body><div id="t"></div><script>
const n = Number(sessionStorage.getItem('l') || 0) + 1; sessionStorage.setItem('l', n);
document.getElementById('t').innerText = 'load ' + n;
</script></body></html>`))
		case "/create-two":
			_, _ = w.Write([]byte(twoSelectsPage))
		case "/secret":
			_, _ = w.Write([]byte(`<html><body>Registration: curl ... --token token-abc:xyz</body></html>`))
		default:
			_, _ = w.Write([]byte(dropdownPage))
		}
	}))
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)

	return srv, base64.StdEncoding.EncodeToString(sum[:]), gotCookie
}

func TestBrowserDropdownAndScreenshots(t *testing.T) {
	requireChrome(t)
	srv, spki, gotCookie := testServer(t)
	defer srv.Close()

	b, err := New(Options{BaseURL: srv.URL, SessionToken: "token-abc:xyz", TrustedSPKI: spki, ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if err = b.Open("/create", "Kubernetes Version", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if *gotCookie != "token-abc:xyz" {
		t.Fatalf("R_SESS cookie not sent, got %q", *gotCookie)
	}

	opts, err := b.DropdownOptions(`[data-testid="clusterBasics__kubernetesVersions"]`, "v1.37.3-rc1+k3s1", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(opts, ",") != "v1.37.2+k3s1,v1.37.3-rc1+k3s1" {
		t.Fatalf("options = %v", opts)
	}

	path, err := b.Screenshot("create dropdown/k3s")
	if err != nil {
		t.Fatal(err)
	}
	png, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) || !strings.HasSuffix(path, "01-create_dropdown_k3s.png") {
		t.Fatalf("screenshot %s invalid: %v", path, err)
	}

	if err = b.Open("/secret", "Registration", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Screenshot("secret"); err == nil || !strings.Contains(err.Error(), "refusing screenshot") {
		t.Fatalf("screenshot of a page showing the session token was not refused: %v", err)
	}

	console, err := b.SaveConsole("run")
	if err != nil {
		t.Fatal(err)
	}
	if log, _ := os.ReadFile(console); !strings.Contains(string(log), "cookie httpOnly") {
		t.Fatalf("console log missing page message or cookie not httpOnly: %q", log)
	}
}

func TestBrowserRejectsUnpinnedCertificate(t *testing.T) {
	requireChrome(t)
	srv, _, _ := testServer(t)
	defer srv.Close()

	b, err := New(Options{BaseURL: srv.URL, ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	err = b.Open("/create", "Kubernetes Version", 15*time.Second)
	if err == nil || !strings.Contains(err.Error(), "ERR_CERT") {
		t.Fatalf("untrusted self-signed certificate not rejected by Chrome: %v", err)
	}
}

func TestBrowserClosesWelcomeDialog(t *testing.T) {
	requireChrome(t)
	srv, spki, _ := testServer(t)
	defer srv.Close()
	dir := t.TempDir()

	b, err := New(Options{BaseURL: srv.URL, TrustedSPKI: spki, ArtifactsDir: dir, WelcomeWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if err = b.Open("/welcome", "Kubernetes Version", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	// The overlay covers the select, so reading the options proves the dialog was closed.
	opts, err := b.DropdownOptions(`[data-testid="clusterBasics__kubernetesVersions"]`, "v1.37.3-rc1+k3s1", 15*time.Second)
	if err != nil || len(opts) != 2 {
		t.Fatalf("dropdown behind the welcome dialog: %v, %v", opts, err)
	}
	if shots, _ := filepath.Glob(filepath.Join(dir, "*-rancher-welcome-dialog.png")); len(shots) != 1 {
		t.Fatalf("expected one screenshot of the welcome dialog, got %v", shots)
	}
}

func TestBrowserReportsUnclosableWelcomeDialog(t *testing.T) {
	requireChrome(t)
	srv, spki, _ := testServer(t)
	defer srv.Close()
	dir := t.TempDir()

	b, err := New(Options{BaseURL: srv.URL, TrustedSPKI: spki, ArtifactsDir: dir, WelcomeWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	err = b.Open("/welcome-stuck", "Kubernetes Version", 30*time.Second)
	if err == nil || !strings.Contains(err.Error(), "no recognizable close control") {
		t.Fatalf("expected an unclosable-dialog error, got %v", err)
	}
	html, readErr := os.ReadFile(filepath.Join(dir, "welcome-dialog.html"))
	if readErr != nil || !strings.Contains(string(html), "Welcome to Rancher Prime") {
		t.Fatalf("dialog markup not saved: %v", readErr)
	}
}

func TestBrowserOpenSurvivesReloadDuringWait(t *testing.T) {
	requireChrome(t)
	srv, spki, _ := testServer(t)
	defer srv.Close()

	b, err := New(Options{BaseURL: srv.URL, TrustedSPKI: spki, ArtifactsDir: t.TempDir(), WelcomeWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if err = b.Open("/reloads", "Kubernetes Version", 30*time.Second); err != nil {
		t.Fatalf("Open must keep waiting across the page reload: %v", err)
	}
}

func TestNavigatedAway(t *testing.T) {
	if !navigatedAway(errors.New("Cannot find context with specified id (-32000)")) ||
		!navigatedAway(errors.New("Execution context was destroyed.")) ||
		!navigatedAway(errors.New("Inspected target navigated or closed (-32000)")) ||
		navigatedAway(context.DeadlineExceeded) {
		t.Fatal("navigatedAway misclassifies errors")
	}
}

// Reopening the same #fragment URL keeps the page, so the version menu must be closed before the CNI check.
func TestBrowserCloseDropdownUncoversNextField(t *testing.T) {
	requireChrome(t)
	srv, spki, _ := testServer(t)
	defer srv.Close()

	b, err := New(Options{BaseURL: srv.URL, SessionToken: "token-abc:xyz", TrustedSPKI: spki, ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if err = b.Open("/create-two#basic", "Kubernetes Version", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err = b.DropdownOptions(`[data-testid="clusterBasics__kubernetesVersions"]`, "rc2", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err = b.CloseDropdown(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err = b.Open("/create-two#basic", "Kubernetes Version", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	opts, err := b.DropdownOptions(`[data-testid="cluster-rke2-cni-select"]`, "calico", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(opts, ",") != "canal,cilium,calico" {
		t.Fatalf("CNI options = %v", opts)
	}
	_, err = b.DropdownOptions(`[data-testid="no-such-select"]`, "x", 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "(field not found)") {
		t.Fatalf("a failed read must describe the field, got %v", err)
	}
}

// After a host reboot the dashboard can render its own 404 page; Open must reload instead of waiting on it.
func TestBrowserOpenReloadsDashboardErrorPage(t *testing.T) {
	requireChrome(t)
	srv, spki, _ := testServer(t)
	defer srv.Close()

	b, err := New(Options{BaseURL: srv.URL, TrustedSPKI: spki, ArtifactsDir: t.TempDir(), WelcomeWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if err = b.Open("/error-once", "local", 30*time.Second); err != nil {
		t.Fatalf("Open must reload past a transient error page: %v", err)
	}
	err = b.Open("/error-always", "local", 12*time.Second)
	if err == nil || !strings.Contains(err.Error(), `dashboard showed "HTTP Error 404: {\"data\":\"\"}"; reloaded`) {
		t.Fatalf("a persistent error page must be reported, got %v", err)
	}
}

// Reopening the same #fragment URL must load the page again, not keep the previous check's page state.
func TestBrowserOpenReloadsSameFragmentURL(t *testing.T) {
	requireChrome(t)
	srv, spki, _ := testServer(t)
	defer srv.Close()

	b, err := New(Options{BaseURL: srv.URL, TrustedSPKI: spki, ArtifactsDir: t.TempDir(), WelcomeWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	for _, want := range []string{"load 1", "load 2"} {
		if err = b.Open("/loads#basic", want, 15*time.Second); err != nil {
			t.Fatalf("Open did not load the page again: %v", err)
		}
	}
}

// A page that never finishes rendering (no error shown) must be reloaded after stallReload.
func TestBrowserOpenReloadsStalledPage(t *testing.T) {
	requireChrome(t)
	srv, spki, _ := testServer(t)
	defer srv.Close()

	b, err := New(Options{BaseURL: srv.URL, TrustedSPKI: spki, ArtifactsDir: t.TempDir(), WelcomeWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.stallReload = 2 * time.Second

	if err = b.Open("/stall-once", "local", 20*time.Second); err != nil {
		t.Fatalf("Open must reload a stalled page: %v", err)
	}
	err = b.Open("/loads", "never shown", 8*time.Second)
	if err == nil || !strings.Contains(err.Error(), "page never showed the text; reloaded") {
		t.Fatalf("a page that never shows the text must be reported with its reloads, got %v", err)
	}
}
