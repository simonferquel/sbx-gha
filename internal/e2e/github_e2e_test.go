//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	e2eRepository = "simonferquel-clanker/sbx-gha-e2e"
	e2eRepoURL    = "https://github.com/" + e2eRepository
	apiBase       = "https://api.github.com"
)

// githubAPI is a minimal client of the GitHub REST API for the end-to-end repository. Its errors carry the
// method, the path, the status and the message of the response, never a header.
type githubAPI struct {
	token string
	// jobWorkflow is the file of the end-to-end repository that the test dispatches.
	jobWorkflow string
	http        *http.Client
}

func newGitHubAPI(token, jobWorkflow string) *githubAPI {
	return &githubAPI{token: token, jobWorkflow: jobWorkflow, http: &http.Client{Timeout: 30 * time.Second}}
}

type workflowRun struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Title      string `json:"display_title"`
}

type workflowJob struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	RunnerName string    `json:"runner_name"`
	Steps      []JobStep `json:"steps"`
}

type repoRunner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Busy   bool   `json:"busy"`
}

func (g *githubAPI) repoPath(format string, args ...any) string {
	return "/repos/" + e2eRepository + fmt.Sprintf(format, args...)
}

// errConflict wraps the 409 answers of the API.
var errConflict = errors.New("conflict")

func (g *githubAPI) do(ctx context.Context, method, path string, body, into any) error {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, apiBase+path, payload)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+g.token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, err := g.http.Do(request)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, urlErrorWithoutURL(err))
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s %s: reading the response: %w", method, path, err)
	}
	if response.StatusCode >= 300 {
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(content, &failure)
		err := fmt.Errorf("%s %s: %s: %s", method, path, response.Status, failure.Message)
		if response.StatusCode == http.StatusConflict {
			err = fmt.Errorf("%w: %w", errConflict, err)
		}
		return err
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(content, into); err != nil {
		return fmt.Errorf("%s %s: decoding the response: %w", method, path, err)
	}
	return nil
}

func urlErrorWithoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

func (g *githubAPI) dispatch(ctx context.Context, runner, marker string, withActions bool) error {
	inputs := map[string]string{"runner": runner, "marker": marker}
	if withActions {
		inputs["with_actions"] = "true"
	}
	body := map[string]any{"ref": "main", "inputs": inputs}
	return g.do(ctx, http.MethodPost, g.repoPath("/actions/workflows/%s/dispatches", g.jobWorkflow), body, nil)
}

func (g *githubAPI) listRuns(ctx context.Context) ([]workflowRun, error) {
	var page struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	err := g.do(ctx, http.MethodGet, g.repoPath("/actions/workflows/%s/runs?event=workflow_dispatch&per_page=100", g.jobWorkflow), nil, &page)
	return page.Runs, err
}

func (g *githubAPI) findRun(ctx context.Context, marker string) (workflowRun, bool, error) {
	runs, err := g.listRuns(ctx)
	if err != nil {
		return workflowRun{}, false, err
	}
	for _, run := range runs {
		if run.Title == marker {
			return run, true, nil
		}
	}
	return workflowRun{}, false, nil
}

func (g *githubAPI) run(ctx context.Context, id int64) (workflowRun, error) {
	var run workflowRun
	err := g.do(ctx, http.MethodGet, g.repoPath("/actions/runs/%d", id), nil, &run)
	return run, err
}

func (g *githubAPI) jobs(ctx context.Context, runID int64) ([]workflowJob, error) {
	var page struct {
		Jobs []workflowJob `json:"jobs"`
	}
	err := g.do(ctx, http.MethodGet, g.repoPath("/actions/runs/%d/jobs", runID), nil, &page)
	return page.Jobs, err
}

// cancelRun cancels a run. A run that is not in progress any more, which the API answers with a conflict,
// is not an error: it is the state a cancellation aims at.
func (g *githubAPI) cancelRun(ctx context.Context, id int64) error {
	err := g.do(ctx, http.MethodPost, g.repoPath("/actions/runs/%d/cancel", id), nil, nil)
	if errors.Is(err, errConflict) {
		return nil
	}
	return err
}

func (g *githubAPI) listRunners(ctx context.Context) ([]repoRunner, error) {
	var page struct {
		Runners []repoRunner `json:"runners"`
	}
	err := g.do(ctx, http.MethodGet, g.repoPath("/actions/runners?per_page=100"), nil, &page)
	return page.Runners, err
}

func (g *githubAPI) deleteRunner(ctx context.Context, id int64) error {
	return g.do(ctx, http.MethodDelete, g.repoPath("/actions/runners/%d", id), nil, nil)
}

// jobLogTail returns the last lines of the log of a job. The jobs print nothing secret.
func (g *githubAPI) jobLogTail(ctx context.Context, jobID int64, lines int) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+g.repoPath("/actions/jobs/%d/logs", jobID), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+g.token)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := g.http.Do(request)
	if err != nil {
		return "", urlErrorWithoutURL(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the job log is not available: %s", response.Status)
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return "", err
	}
	all := strings.Split(strings.TrimRight(string(content), "\n"), "\n")
	return strings.Join(all[max(0, len(all)-lines):], "\n"), nil
}
