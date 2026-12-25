package releasebot

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Read only the artifact belonging to this workflow run. Its ID list is smaller than a single page of logs.
func (g *gitHub) qaseRunIDs(ctx context.Context, gate GateRun, titles []string) (map[string]int64, error) {
	var list struct {
		Artifacts []struct {
			ID      int64
			Expired bool
			Name    string
		}
	}
	path := fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts?name=qase-run-ids", gate.Repo, gate.ID)
	if _, err := g.getJSON(ctx, path, &list); err != nil {
		return nil, fmt.Errorf("list Qase artifacts: %w", err)
	}
	if len(list.Artifacts) != 1 || list.Artifacts[0].Name != "qase-run-ids" ||
		list.Artifacts[0].Expired || list.Artifacts[0].ID <= 0 {
		return nil, errors.New("expected one available qase-run-ids artifact")
	}

	path = fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", gate.Repo, list.Artifacts[0].ID)
	resp, err := g.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		// Redirect URLs can contain temporary download credentials.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}

		return nil, fmt.Errorf("download Qase artifact: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download Qase artifact: %s", resp.Status)
	}

	return decodeQaseIDs(resp.Body, titles)
}

func decodeQaseIDs(body io.Reader, titles []string) (map[string]int64, error) {
	const limit = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read Qase archive: %w", err)
	}
	if len(raw) > limit {
		return nil, errors.New("Qase archive exceeds 64 KiB")
	}

	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("open Qase archive: %w", err)
	}
	if len(archive.File) != 1 || archive.File[0].Name != "qase-run-ids.json" || archive.File[0].UncompressedSize64 > limit {
		return nil, errors.New("expected qase-run-ids.json in the Qase archive")
	}

	file, err := archive.File[0].Open()
	if err != nil {
		return nil, fmt.Errorf("open Qase run IDs: %w", err)
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read Qase run IDs: %w", err)
	}
	if len(data) > limit {
		return nil, errors.New("Qase run IDs exceed 64 KiB")
	}

	var ids map[string]int64
	if err = json.Unmarshal(data, &ids); err != nil {
		return nil, fmt.Errorf("decode Qase run IDs: %w", err)
	}
	if len(ids) != len(titles) {
		return nil, fmt.Errorf("expected %d Qase titles, got %d", len(titles), len(ids))
	}
	for _, title := range titles {
		if ids[title] <= 0 {
			return nil, fmt.Errorf("missing Qase run ID for %q", title)
		}
	}

	return ids, nil
}
