package triageeval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeConsole map[string]string

func (f fakeConsole) ConsoleText(_ context.Context, buildURL string) (string, error) {
	log, ok := f[buildURL]
	if !ok {
		return "", errors.New("404")
	}

	return log, nil
}

func TestHarvestDraftsFailedBuildsOnly(t *testing.T) {
	redBuild := "https://mower.example/job/distros_qa/job/rke2-tests/job/rke2_cluster_reset_qainfra/15/"
	greenBuild := "https://mower.example/job/distros_qa/job/rke2-tests/job/rke2_validate_qainfra/14/"
	labels := map[string]string{
		redBuild:   "rke2_cluster_reset_qainfra #15 FAILURE: PASS per issue 381 (only Ingress SSH-to-ClusterIP failed)",
		greenBuild: "rke2_validate_qainfra #14 SUCCESS: PASS",
	}
	src := fakeConsole{redBuild: "[Pipeline] { (Run TestCombination)\nError: boom\nFinished: FAILURE\n"}
	dir := t.TempDir()

	ids, err := Harvest(context.Background(), src, labels, dir)
	if err != nil || len(ids) != 1 || ids[0] != "rke2_cluster_reset_qainfra-15" {
		t.Fatalf("ids %v, err %v", ids, err)
	}

	drafts, loadErr := LoadCases(dir, Filter{})
	if loadErr != nil || len(drafts) != 1 {
		t.Fatalf("drafts must load as cases: %v, %d", loadErr, len(drafts))
	}
	d := drafts[0]
	if d.Label.Status != labelDraft || !strings.Contains(d.Label.Note, "issue 381") || d.Job.Product != "rke2" ||
		d.Job.Path != "distros_qa/rke2-tests/rke2_cluster_reset_qainfra" {
		t.Fatalf("draft %+v", d)
	}
	info, statErr := os.Stat(filepath.Join(dir, "logs", ids[0]+".log"))
	if statErr != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the log must be private: %v %v", info.Mode(), statErr)
	}
}

func TestHarvestReportsTheBuildItCouldNotFetch(t *testing.T) {
	missing := "https://mower.example/job/distros_qa/job/k3s-tests/job/k3s_validate/3/"
	labels := map[string]string{missing: "k3s_validate #3 FAILURE: product"}

	_, err := Harvest(context.Background(), fakeConsole{}, labels, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("error %v must name the build", err)
	}
}
