package releasebot

import (
	"fmt"
	"strconv"
)

// JobFilter selects Jenkins jobs to omit when starting a release.
type JobFilter struct {
	Phases []string
	Jobs   []string
}

// Resolve against the requested products before checking jobs on Jenkins. Split groups keep their RC assignments.
func (r Request) jobExclusions(m *Matrix) (map[*MatrixJob]string, error) {
	if r.Exclude == nil {
		return nil, nil
	}

	jobs := map[string][]*MatrixJob{}
	phases := map[string][]*MatrixJob{}
	for i := range m.Jobs {
		j := &m.Jobs[i]
		if (j.Product == "k3s" && len(r.K3s) == 0) || (j.Product == "rke2" && len(r.RKE2) == 0) {
			continue
		}
		jobs[j.Name] = append(jobs[j.Name], j)
		phase := strconv.Itoa(j.Phase)
		scoped := j.Product + ":" + phase
		phases[phase] = append(phases[phase], j)
		phases[scoped] = append(phases[scoped], j)
	}

	excluded := make(map[*MatrixJob]string)
	for _, phase := range r.Exclude.Phases {
		if len(phases[phase]) == 0 {
			return nil, fmt.Errorf("unknown --skip-phase %q for the requested products", phase)
		}
		for _, j := range phases[phase] {
			excluded[j] = "--skip-phase " + phase
		}
	}
	for _, name := range r.Exclude.Jobs {
		if len(jobs[name]) == 0 {
			return nil, fmt.Errorf("unknown --skip-job %q for the requested products", name)
		}
		for _, j := range jobs[name] {
			excluded[j] = "--skip-job " + name
		}
	}

	// A handoff can skip a phase barrier, but a retained job still needs every explicit prerequisite.
	var remaining []JenkinsJob
	for i := range m.Jobs {
		j := &m.Jobs[i]
		if excluded[j] == "" {
			remaining = append(remaining, JenkinsJob{Name: j.Name, Product: j.Product, DependsOn: j.DependsOn})
		}
	}
	if err := validateDependencies(remaining); err != nil {
		return nil, fmt.Errorf("skip includes a required dependency: %w", err)
	}

	return excluded, nil
}
