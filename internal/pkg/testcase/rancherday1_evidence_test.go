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
	r := types.SpecReport{LeafNodeText: name, LeafNodeType: types.NodeTypeIt, State: state}
	for _, p := range paths {
		r.ReportEntries = append(r.ReportEntries,
			types.ReportEntry{Name: qase.ScreenshotEntry, Value: types.WrapEntryValue(p)})
	}

	return r
}

func evidenceRun(t *testing.T, specs []types.SpecReport) string {
	t.Helper()
	dir := t.TempDir()
	for i := range specs {
		entries := specs[i].ReportEntries
		for j := range entries {
			entries[j].Value = types.WrapEntryValue(filepath.Join(dir, "screenshots", entries[j].StringRepresentation()))
		}
	}
	r := &RancherDay1{artifactsDir: dir, rancherVersion: "v2.16.2", RancherDay1Config: RancherDay1Config{
		Product: "rke2", Version: "v1.37.3-rc1+rke2r1", DataURL: "https://example.com/data.json",
		KDMSource: "https://github.com/rancher/kontainer-driver-metadata/pull/1", KDMBranch: "dev-v2.16",
		RunImport: true, Targets: []Target{{Version: "v1.37.3-rc1+rke2r1", PreviousVersion: "v1.37.2+rke2r1"}},
	}}
	path, err := r.WriteEvidence(specs, "RKE2", []EvidenceSection{
		{Title: "Check KDM", Specs: []string{"create", "edit dropdown"}},
		{Title: "Import and Upgrade", Specs: []string{"import", "upgrade"}},
		{Title: "Final cluster list after the host reboot", Specs: []string{"reboot"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "kdm-evidence.md" {
		t.Errorf("path = %s", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func passingRun() []types.SpecReport {
	return []types.SpecReport{
		evidenceSpec("create", types.SpecStatePassed, "02-create.png", "03-create-cni.png"),
		evidenceSpec("edit dropdown", types.SpecStatePassed, "05-edit.png"),
		evidenceSpec("snapshot", types.SpecStateSkipped), // deselected step
		evidenceSpec("import", types.SpecStatePassed),    // no screenshot: left out of its section
		evidenceSpec("upgrade", types.SpecStatePassed, "06-upgraded.png"),
		evidenceSpec("reboot", types.SpecStatePassed, "07-after-reboot.png"),
		{LeafNodeType: types.NodeTypeAfterSuite, State: types.SpecStateFailed}, // cleanup doesn't void evidence
	}
}

func TestWriteEvidenceCommentOnPass(t *testing.T) {
	got := evidenceRun(t, passingRun())
	for _, want := range []string{
		"# RKE2\n## Rancher v2.16.2 on v1.37.3-rc1+rke2r1\n",
		"### KDM\nhttps://example.com/data.json\n\nKDM PR https://github.com/rancher/kontainer-driver-metadata/pull/1, " +
			"base branch `dev-v2.16`.",
		"- Rancher v2.16.2 on a rke2 v1.37.3-rc1+rke2r1 host cluster\n" +
			"- v1.37.3-rc1+rke2r1 (imported cluster upgraded from v1.37.2+rke2r1)\n",
		"### Tests performed\n\n- create\n- edit dropdown\n- import\n- upgrade\n- reboot\n",
		"### Check KDM\n\n- create: `screenshots/02-create.png`, `screenshots/03-create-cni.png`\n" +
			"- edit dropdown: `screenshots/05-edit.png`\n",
		"### Import and Upgrade\n\n- upgrade: `screenshots/06-upgraded.png`\n",
		"### Final cluster list after the host reboot\n\n- reboot: `screenshots/07-after-reboot.png`\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("comment lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Do not post") || strings.Contains(got, "- snapshot") {
		t.Errorf("passing run blocked or lists a skipped spec:\n%s", got)
	}
}

func TestWriteEvidenceNoCommentOnFailure(t *testing.T) {
	specs := passingRun()
	specs[4].State = types.SpecStateFailed
	specs[4].ReportEntries = append(specs[4].ReportEntries, types.ReportEntry{
		Name: qase.FailureScreenshotEntry, Value: types.WrapEntryValue("08-FAILED-upgrade-page.png"),
	})
	got := evidenceRun(t, specs)
	if !strings.Contains(got, "**Do not post this run to the KDM issue.** These did not pass:\n\n- upgrade (failed)") {
		t.Errorf("failed run not blocked:\n%s", got)
	}
	for _, bad := range []string{"### Tests performed", "## Rancher", "FAILED"} {
		if strings.Contains(got, bad) {
			t.Errorf("failed run contains %q:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "| `screenshots/02-create.png` | create | passed |") {
		t.Errorf("screenshot table missing:\n%s", got)
	}
}

func TestWriteEvidenceNothingPassed(t *testing.T) {
	got := evidenceRun(t, []types.SpecReport{evidenceSpec("create", types.SpecStateSkipped)})
	if !strings.Contains(got, "no spec passed") {
		t.Fatalf("evidence:\n%s", got)
	}
}

// shortRun writes kdm-evidence-short.md for a k3s run whose reboot spec has a before and an after screenshot.
func shortRun(t *testing.T, upgrade types.SpecState) string {
	t.Helper()
	dir := t.TempDir()
	shot := func(name string) string { return filepath.Join(dir, "screenshots", name) }
	specs := []types.SpecReport{
		evidenceSpec("create", types.SpecStatePassed, shot("02-create-dropdown.png"), shot("03-create-cni-dropdown.png")),
		evidenceSpec("provision", types.SpecStatePassed, shot("04-custom-provisioned.png")),
		evidenceSpec("edit dropdown", types.SpecStatePassed, shot("05-import-upgrade-dropdown.png")),
		evidenceSpec("upgrade", upgrade, shot("06-imported-upgraded.png")),
		evidenceSpec("reboot", types.SpecStatePassed,
			shot("07-"+PreRebootShot+".png"), shot("08-rancher-after-host-reboot.png")),
	}
	r := &RancherDay1{artifactsDir: dir, rancherVersion: "v2.16.2", RancherDay1Config: RancherDay1Config{
		Product: "k3s", Version: "v1.37.4-rc1+k3s1", DataURL: "https://example.com/data.json",
		Targets: []Target{{Version: "v1.37.4-rc1+k3s1"}},
	}}
	path, err := r.WriteShortEvidence(specs, "K3S", []EvidenceSection{
		{Title: "Create cluster dropdown", Specs: []string{"create"}},
		{Title: "Imported cluster upgrade dropdown", Specs: []string{"edit dropdown"}},
		{
			Title: "Final cluster list before the host reboot", Specs: []string{"reboot"},
			Shot: func(p string) bool { return strings.Contains(p, PreRebootShot) },
		},
	})
	if err != nil || filepath.Base(path) != "kdm-evidence-short.md" {
		t.Fatalf("WriteShortEvidence = %s, %v", path, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func TestWriteShortEvidence(t *testing.T) {
	got := shortRun(t, types.SpecStatePassed)
	for _, want := range []string{
		"## Rancher v2.16.2 on v1.37.4-rc1+k3s1\n",
		"### KDM\nhttps://example.com/data.json\n",
		"### Versions tested\n\n- Rancher v2.16.2 on a k3s v1.37.4-rc1+k3s1 host cluster\n- v1.37.4-rc1+k3s1\n",
		"### Tests performed\n\n- create\n- provision\n- edit dropdown\n- upgrade\n- reboot\n",
		"### Create cluster dropdown\n\n- create: `screenshots/02-create-dropdown.png`, " +
			"`screenshots/03-create-cni-dropdown.png`\n",
		"### Imported cluster upgrade dropdown\n\n- edit dropdown: `screenshots/05-import-upgrade-dropdown.png`\n",
		"### Final cluster list before the host reboot\n\n- reboot: `screenshots/07-" + PreRebootShot + ".png`\n",
		"| `screenshots/07-" + PreRebootShot + ".png` | reboot | passed |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("short evidence lacks %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"after-host-reboot", "custom-provisioned", "imported-upgraded"} {
		if strings.Contains(got, bad) {
			t.Errorf("short evidence contains %q:\n%s", bad, got)
		}
	}
}

func TestWriteShortEvidenceBlocksFailedRun(t *testing.T) {
	if got := shortRun(t, types.SpecStateFailed); !strings.Contains(got, "**Do not post this run to the KDM issue.**") {
		t.Errorf("a failed run must block the short comment too:\n%s", got)
	}
}
