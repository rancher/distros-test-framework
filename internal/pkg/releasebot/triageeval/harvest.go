package triageeval

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ConsoleSource reads a build's console text; the bot's Jenkins client is one.
type ConsoleSource interface {
	ConsoleText(ctx context.Context, buildURL string) (string, error)
}

// failedNote matches a captain's note on a failed build ("rke2_x_qainfra #15 FAILURE: ..."), the ones the bot triages.
var failedNote = regexp.MustCompile(`#\d+ FAILURE\b`)

// Harvest drafts one case per failed build in labels (build URL to note), with its log, under dir.
// Drafts hold internal hosts and addresses: dir must stay private, outside any repository.
func Harvest(ctx context.Context, src ConsoleSource, labels map[string]string, dir string) ([]string, error) {
	mkdirErr := os.MkdirAll(filepath.Join(dir, "logs"), 0o700)
	if mkdirErr != nil {
		return nil, fmt.Errorf("create %s: %w", dir, mkdirErr)
	}

	var urls []string
	for u, note := range labels {
		if failedNote.MatchString(note) {
			urls = append(urls, u)
		}
	}
	sort.Strings(urls)

	var written []string
	for _, buildURL := range urls {
		id, draftErr := harvestOne(ctx, src, buildURL, labels[buildURL], dir)
		if draftErr != nil {
			return written, draftErr
		}
		written = append(written, id)
	}

	return written, nil
}

func harvestOne(ctx context.Context, src ConsoleSource, buildURL, note, dir string) (string, error) {
	j, parseErr := jobFromURL(buildURL)
	if parseErr != nil {
		return "", parseErr
	}
	id := j.Name + "-" + filepath.Base(strings.TrimRight(buildURL, "/"))

	log, fetchErr := src.ConsoleText(ctx, buildURL)
	if fetchErr != nil {
		return "", fmt.Errorf("fetch console of %s: %w", buildURL, fetchErr)
	}
	logErr := os.WriteFile(filepath.Join(dir, "logs", id+".log"), []byte(log), 0o600)
	if logErr != nil {
		return "", fmt.Errorf("write log of %s: %w", id, logErr)
	}

	draft := Case{
		ID: id, Suite: "decision", Description: "harvested from a labeled build; describe the failure",
		Log: "logs/" + id + ".log", Job: j,
		Expect: Expect{Action: actionAsk, Buckets: []string{"UNKNOWN"}, Cause: "TODO: the root cause, for the judge"},
		Label:  Label{Status: labelDraft, By: "harvest", Note: note},
	}
	raw, marshalErr := yaml.Marshal(&draft)
	if marshalErr != nil {
		return "", fmt.Errorf("encode draft %s: %w", id, marshalErr)
	}
	caseErr := os.WriteFile(filepath.Join(dir, id+".yaml"), raw, 0o600)
	if caseErr != nil {
		return "", fmt.Errorf("write draft %s: %w", id, caseErr)
	}

	return id, nil
}

// jobFromURL reads .../job/<folder>/job/<name>/<build>/ into the job path and name.
func jobFromURL(buildURL string) (Job, error) {
	u, parseErr := url.Parse(buildURL)
	if parseErr != nil {
		return Job{}, fmt.Errorf("parse build URL %q: %w", buildURL, parseErr)
	}

	var path []string
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "job" {
			path = append(path, parts[i+1])
		}
	}
	if len(path) == 0 {
		return Job{}, fmt.Errorf("build URL %q names no job", buildURL)
	}

	j := Job{Name: path[len(path)-1], Path: strings.Join(path, "/"), BuildURL: buildURL}
	switch {
	case strings.Contains(j.Path, "rke2"):
		j.Product = "rke2"
	case strings.Contains(j.Path, "k3s"):
		j.Product = "k3s"
	}

	return j, nil
}
