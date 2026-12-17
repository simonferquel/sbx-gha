package scaler

import (
	"context"
	"fmt"
	"slices"

	"github.com/actions/scaleset"

	"github.com/simonferquel/sbx-gha/internal/config"
)

// defaultRunnerGroupID is the ID of the default runner group, the one the scaleset example uses.
// Client.GetRunnerGroupByName is only needed for other groups.
const defaultRunnerGroupID = 1

// EnsureScaleSet returns the ID of the pool's scale set in the default runner
// group. It creates the scale set when missing and updates its labels when they
// differ from the pool's. It never deletes a scale set.
func EnsureScaleSet(ctx context.Context, client ScaleSetClient, pool config.Pool) (int, error) {
	labels := scaleSetLabels(pool)

	existing, err := client.GetRunnerScaleSet(ctx, defaultRunnerGroupID, pool.Name)
	if err != nil {
		return 0, fmt.Errorf("look up scale set %q: %w", pool.Name, err)
	}

	if existing == nil {
		created, err := client.CreateRunnerScaleSet(ctx, &scaleset.RunnerScaleSet{
			Name:          pool.Name,
			RunnerGroupID: defaultRunnerGroupID,
			Labels:        labels,
		})
		if err != nil {
			return 0, fmt.Errorf("create scale set %q: %w", pool.Name, err)
		}
		return created.ID, nil
	}

	if sameLabelNames(existing.Labels, labels) {
		return existing.ID, nil
	}
	update := &scaleset.RunnerScaleSet{
		Name:          existing.Name,
		RunnerGroupID: existing.RunnerGroupID,
		Labels:        labels,
	}
	if _, err := client.UpdateRunnerScaleSet(ctx, existing.ID, update); err != nil {
		return 0, fmt.Errorf("update labels of scale set %q: %w", pool.Name, err)
	}
	return existing.ID, nil
}

func scaleSetLabels(pool config.Pool) []scaleset.Label {
	var labels []scaleset.Label
	for _, name := range append([]string{pool.Name}, pool.Labels...) {
		if !slices.ContainsFunc(labels, func(l scaleset.Label) bool { return l.Name == name }) {
			labels = append(labels, scaleset.Label{Name: name})
		}
	}
	return labels
}

func sameLabelNames(a, b []scaleset.Label) bool {
	names := func(labels []scaleset.Label) []string {
		out := make([]string, len(labels))
		for i, label := range labels {
			out[i] = label.Name
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(names(a), names(b))
}
