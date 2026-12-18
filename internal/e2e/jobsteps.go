package e2e

import (
	"errors"
	"fmt"
)

// JobStep is a step of a workflow job as the GitHub API reports it.
type JobStep struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

// CheckSteps requires every step named in required to be present with the conclusion success.
// Steps that are not required are ignored.
func CheckSteps(steps []JobStep, required []string) error {
	conclusions := make(map[string]string, len(steps))
	for _, step := range steps {
		conclusions[step.Name] = step.Conclusion
	}
	var problems []error
	for _, name := range required {
		conclusion, found := conclusions[name]
		switch {
		case !found:
			problems = append(problems, fmt.Errorf("step %q is missing", name))
		case conclusion != "success":
			problems = append(problems, fmt.Errorf("step %q concluded %q, want %q", name, conclusion, "success"))
		}
	}
	return errors.Join(problems...)
}
