package qase

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/onsi/ginkgo/v2/types"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func shotSpec(name string, state types.SpecState, paths ...string) types.SpecReport {
	r := types.SpecReport{LeafNodeText: name, State: state}
	for _, p := range paths {
		r.ReportEntries = append(r.ReportEntries, types.ReportEntry{Name: ScreenshotEntry, Value: types.WrapEntryValue(p)})
	}
	r.ReportEntries = append(r.ReportEntries, types.ReportEntry{Name: "other", Value: types.WrapEntryValue("x")})

	return r
}

// TestCaseResultsAttachScreenshots uploads each case's evidence and failure screenshots and sends their
// hashes with its result; a file that fails to upload is left out without losing the result.
func TestCaseResultsAttachScreenshots(t *testing.T) {
	dir := t.TempDir()
	create, list := filepath.Join(dir, "01-create.png"), filepath.Join(dir, "02-list.png")
	failed := filepath.Join(dir, "03-FAILED-import-page.png")
	for _, p := range []string{create, list, failed} {
		if err := os.WriteFile(p, []byte("png "+p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	report := &types.Report{SpecReports: types.SpecReports{
		shotSpec("create dropdown", types.SpecStatePassed, create),
		shotSpec("provision", types.SpecStatePassed, list, filepath.Join(dir, "missing.png")),
		shotSpec("deploy", types.SpecStatePassed),
		shotSpec("import", types.SpecStateFailed),
	}}
	imp := &report.SpecReports[3]
	imp.ReportEntries = append(imp.ReportEntries,
		types.ReportEntry{Name: FailureScreenshotEntry, Value: types.WrapEntryValue(failed)})

	results := map[int64][]string{}
	uploads := 0
	c := testClient(t, fakeQaseUploads(t, results, &uploads))

	cases := CaseSpecs{173: {"create dropdown", "provision"}, 171: {"deploy"}, 169: {"import"}}
	if err := c.SpecReportCaseResultsToRun(c.Ctx, &driver.Cluster{}, report, cases, 7, "summary"); err != nil {
		t.Fatal(err)
	}
	want := map[int64][]string{
		173: {"h-01-create.png", "h-02-list.png"}, 171: nil, 169: {"h-03-FAILED-import-page.png"},
	}
	if !reflect.DeepEqual(results, want) || uploads != 3 {
		t.Fatalf("results %v (uploads %d), want %v", results, uploads, want)
	}
}

func TestScreenshotsIgnoresOtherEntries(t *testing.T) {
	r := shotSpec("s", types.SpecStatePassed, "a.png", "b.png")
	if got := Screenshots(&r); strings.Join(got, ",") != "a.png,b.png" {
		t.Fatalf("Screenshots = %v", got)
	}
}

// fakeQaseUploads answers uploads with "h-<file name>" and records each result's attachments by case.
func fakeQaseUploads(t *testing.T, results map[int64][]string, uploads *int) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/attachment/K3SRKE2":
			f, _, err := r.FormFile("file")
			if err != nil {
				t.Errorf("upload without file: %v", err)
				return
			}
			body, _ := io.ReadAll(f)
			*uploads++
			_, _ = w.Write([]byte(`{"status":true,"result":[{"hash":"h-` + filepath.Base(string(body)) + `"}]}`))
		case r.URL.Path == "/v1/result/K3SRKE2/7":
			var got struct {
				CaseID      int64    `json:"case_id"`
				Attachments []string `json:"attachments"`
			}
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("decode result: %v", err)
			}
			results[got.CaseID] = got.Attachments
			_, _ = w.Write([]byte(`{"status":true,"result":{"case_id":1,"hash":"r"}}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}
}
