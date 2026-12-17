package releasebot

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestSkipRancherJobsInShippedMatrix(t *testing.T) {
	m, err := LoadMatrixWithRef("../../../config/releasebot/matrix.yaml", "")
	if err != nil {
		t.Fatal(err)
	}
	req := ParseRequest("v1.35.12-rc3+k3s1 v1.35.12-rc3+rke2r1 baler")
	base, err := buildPlan(t.Context(), req, m, testNow, "rb-skip", nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"k3s-deploy-rancher-community", "k3s-deploy-rancher-prime-release", "k3s-deploy-rancher-prime-staging"}
	for _, tc := range []struct {
		filter    JobFilter
		wantNames []string
	}{
		{JobFilter{Phases: []string{"k3s:5"}}, names},
		{JobFilter{Jobs: names}, names},
		{JobFilter{Jobs: names[:1]}, names[:1]},
		{JobFilter{Phases: []string{"k3s:5"}, Jobs: names[:1]}, names},
	} {
		filtered := req
		filtered.Exclude = &tc.filter
		p, planErr := buildPlan(t.Context(), filtered, m, testNow, "rb-skip", nil)
		if planErr != nil {
			t.Fatal(planErr)
		}

		var omitted []string
		for _, job := range p.Excluded {
			omitted = append(omitted, job.Path)
		}
		want := slices.DeleteFunc(slices.Clone(base.Jobs), func(j JenkinsJob) bool {
			return slices.Contains(tc.wantNames, j.Name)
		})
		if !slices.Equal(omitted, tc.wantNames) || !reflect.DeepEqual(p.Jobs, want) ||
			!reflect.DeepEqual(p.Workflows, base.Workflows) ||
			!slices.Equal(p.QaseTitles, base.QaseTitles) || !strings.Contains(planSummary(p), "Excluded by captain") {
			t.Fatalf("filter=%+v excluded=%v jobs=%d (want %d)", tc.filter, omitted, len(p.Jobs), len(want))
		}
	}
}

func TestSkipFiltersRejectEmptyPlan(t *testing.T) {
	shipped, err := LoadMatrixWithRef("../../../config/releasebot/matrix.yaml", "")
	if err != nil {
		t.Fatal(err)
	}
	split := loadMatrixText(t, `
controllers: {mower: {url: https://mower.example, maxConcurrent: 2}}
jobs:
  - {name: tarball, product: k3s, controller: mower, path: tarball, split: install, phase: 1, code: t}
  - {name: rpm, product: k3s, controller: mower, path: rpm, split: install, phase: 1, code: r}
`)
	req := ParseRequest("v1.35.12-rc3+k3s1")
	for _, tc := range []struct {
		matrix *Matrix
		filter JobFilter
	}{
		{shipped, JobFilter{Phases: []string{"1", "2", "3", "4", "5"}}},
		{split, JobFilter{Jobs: []string{"tarball"}}},
	} {
		req.Exclude = &tc.filter
		p, planErr := buildPlan(t.Context(), req, tc.matrix, testNow, "rb", nil)
		if planErr == nil || !strings.Contains(planErr.Error(), "no Jenkins jobs") || p != nil {
			t.Fatalf("filter %+v: got plan=%t, err=%v", tc.filter, p != nil, planErr)
		}
	}
}

func TestSkipFiltersRejectUnmatchedAndRequiredJobs(t *testing.T) {
	m := loadMatrixText(t, phasedMatrix)
	req := ParseRequest("v1.35.12-rc3+rke2r1")
	req.Exclude = &JobFilter{Phases: []string{"k3s:5"}}
	res := &fakeResolver{}
	if _, err := buildPlan(t.Context(), req, m, testNow, "rb", res); err == nil || !strings.Contains(err.Error(), "k3s:5") {
		t.Fatalf("wrong product phase: %v", err)
	}
	req.Exclude = &JobFilter{Jobs: []string{"typo"}}
	if _, err := buildPlan(t.Context(), req, m, testNow, "rb", res); err == nil || !strings.Contains(err.Error(), "typo") {
		t.Fatalf("unknown job: %v", err)
	}
	m.Jobs[len(m.Jobs)-1].DependsOn = []string{"conf"}
	req.Exclude = &JobFilter{Jobs: []string{"conf"}}
	if _, err := buildPlan(t.Context(), req, m, testNow, "rb", res); err == nil ||
		!strings.Contains(err.Error(), "depends on") {
		t.Fatalf("excluded prerequisite: %v", err)
	}
	if res.checks != 0 || res.gaCalls != 0 {
		t.Fatalf("invalid filters reached the resolver: %+v", res)
	}
}

func TestSkipPhaseOnExecuteAndResume(t *testing.T) {
	f := newFakeJenkins(t)
	app, prepared := terminalPlan(t, f)
	app.cfg.SkipWorkflows = true
	m := loadMatrixText(t, `
controllers: {mower: {url: https://mower.example, maxConcurrent: 2}}
jobs:
  - {name: smoke, product: rke2, controller: mower, path: smoke, phase: 1, code: a}
  - {name: rancher, product: rke2, controller: mower, path: rancher, phase: 2, code: b}
  - {name: conf, product: rke2, controller: mower, path: conf, phase: 3, code: c}
`)
	m.Controller["mower"] = prepared.Matrix.Controller["mower"]
	req := ParseRequest("v1.35.12-rc3+rke2r1")
	req.Exclude = &JobFilter{Phases: []string{"2"}}
	res := &fakeResolver{jobs: map[string][]string{"smoke": {}, "conf": {}}}
	p, err := buildPlan(t.Context(), req, m, testNow, "rb", res)
	if err != nil || len(p.Jobs) != 2 || res.checks != 2 || !slices.Equal(p.Jobs[1].DependsOn, []string{"smoke"}) {
		t.Fatalf("phase 3 should wait for phase 1: plan=%+v err=%v", p, err)
	}
	prepared.Plan, prepared.Matrix = p, m

	var saved Progress
	h := &hooks{Save: func(progress Progress) error {
		if progress.Stage == StageDispatched {
			saved = progress.clone()
		}

		return nil
	}}
	if err = app.Execute(t.Context(), prepared, h); err != nil {
		t.Fatal(err)
	}
	if len(saved.Jobs) != 2 || f.count("smoke") != 1 || f.count("conf") != 1 || f.count("rancher") != 0 {
		t.Fatalf("unexpected saved jobs or triggers: %+v", saved.Jobs)
	}

	// Replay the pre-Jenkins checkpoint as an independent run against a fresh fake controller.
	f2 := newFakeJenkins(t)
	resumedApp, _ := terminalPlan(t, f2)
	if err = resumedApp.Resume(t.Context(), &saved, &hooks{Notify: resumedApp.cfg.Log}); err != nil {
		t.Fatal(err)
	}
	if f2.count("smoke") != 1 || f2.count("conf") != 1 || f2.count("rancher") != 0 {
		t.Fatalf("unexpected triggers on resume: %v", f2.triggers)
	}
}
