package testcase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onsi/ginkgo/v2/types"

	"github.com/rancher/distros-test-framework/internal/pkg/qase"
)

func evidenceSpec(name string, state types.SpecState, paths ...string) types.SpecReport {
	r := types.SpecReport{LeafNodeText: name, State: state}
	for _, p := range paths {
		r.ReportEntries = append(r.ReportEntries,
			types.ReportEntry{Name: qase.ScreenshotEntry, Value: types.WrapEntryValue(p)})
	}

	return r
}

func TestWriteEvidence(t *testing.T) {
	dir := t.TempDir()
	shot := func(n string) string { return filepath.Join(dir, "screenshots", n) }
	specs := types.SpecReports{
		evidenceSpec("connect", types.SpecStatePassed, shot("01-rancher-logged-in.png")),
		evidenceSpec("create for v2", types.SpecStatePassed,
			shot("02-create-dropdown-v2.png"), shot("03-create-cni-v2.png")),
		evidenceSpec("provision for v2", types.SpecStatePassed, shot("04-custom-provisioned-v2.png")),
		evidenceSpec("import dropdown for v2", types.SpecStateFailed, shot("05-import-upgrade-dropdown-v2.png")),
		evidenceSpec("upgrade for v2", types.SpecStateSkipped),
		evidenceSpec("reboot", types.SpecStatePassed, shot("06-rancher-after-host-reboot.png")),
	}
	// Failure screenshots go to Qase, not into the KDM index.
	specs[3].ReportEntries = append(specs[3].ReportEntries, types.ReportEntry{
		Name: qase.FailureScreenshotEntry, Value: types.WrapEntryValue(shot("07-FAILED-import-clusters.png")),
	})
	r := &RancherDay1{artifactsDir: dir}
	path, err := r.WriteEvidence(specs, []string{"create for v2", "create for v3", "import dropdown for v2"},
		[]string{"provision for v2", "upgrade for v2", "reboot"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		"1. `screenshots/02-create-dropdown-v2.png`: create for v2 (passed)\n" +
			"2. `screenshots/03-create-cni-v2.png`: create for v2 (passed)\n" +
			"3. `screenshots/05-import-upgrade-dropdown-v2.png`: import dropdown for v2 (failed)\n" +
			"4. Final cluster list: `screenshots/06-rancher-after-host-reboot.png`: reboot (passed)\n",
		"| `screenshots/01-rancher-logged-in.png` | connect | passed |",
		"| `screenshots/04-custom-provisioned-v2.png` | provision for v2 | passed |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("index lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "FAILED") {
		t.Errorf("index lists a failure screenshot:\n%s", got)
	}
	if filepath.Base(path) != "kdm-evidence.md" {
		t.Errorf("path = %s", path)
	}
}

func TestEvidenceIndexWithoutScreenshots(t *testing.T) {
	got := evidenceIndex(types.SpecReports{evidenceSpec("create for v2", types.SpecStateSkipped)},
		[]string{"create for v2"}, []string{"reboot"}, func(p string) string { return p })
	if !strings.Contains(got, "No KDM screenshots were taken.") {
		t.Fatalf("index:\n%s", got)
	}
}
