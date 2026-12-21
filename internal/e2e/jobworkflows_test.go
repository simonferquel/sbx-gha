package e2e

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func loadWorkflow(t *testing.T, name string) map[string]any {
	t.Helper()
	content, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(content, &workflow); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return workflow
}

func stepsOf(t *testing.T, workflow map[string]any) []any {
	t.Helper()
	jobs, _ := workflow["jobs"].(map[string]any)
	job, _ := jobs["job"].(map[string]any)
	steps, ok := job["steps"].([]any)
	if !ok {
		t.Fatal("the workflow has no job named job with steps")
	}
	return steps
}

func TestLocalJobWorkflowIsTheCloudOneWithoutTheStepsThatNeedADockerEngine(t *testing.T) {
	cloud, local := loadWorkflow(t, "job.yml"), loadWorkflow(t, "job-local.yml")
	dockerSteps := map[string]bool{"Run a container": true, "Build an image": true, "Run a container action": true}

	var wantSteps []any
	for _, step := range stepsOf(t, cloud) {
		fields := step.(map[string]any)
		if dockerSteps[fields["name"].(string)] {
			continue
		}
		if run, ok := fields["run"].(string); ok {
			fields["run"] = strings.ReplaceAll(run, "job.yml", "job-local.yml")
		}
		wantSteps = append(wantSteps, fields)
	}

	if got := stepsOf(t, local); !reflect.DeepEqual(got, wantSteps) {
		t.Errorf("steps of job-local.yml = %v\nwant those of job.yml without the Docker steps: %v", got, wantSteps)
	}
	for _, workflow := range []map[string]any{cloud, local} {
		delete(workflow, "name")
		delete(workflow["jobs"].(map[string]any)["job"].(map[string]any), "steps")
	}
	if !reflect.DeepEqual(local, cloud) {
		t.Errorf("job-local.yml differs from job.yml beyond its name and steps:\n%v\n%v", local, cloud)
	}
}
