package scaler

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/actions/scaleset"

	"github.com/simonferquel/sbx-gha/internal/config"
)

type fakeScaleSets struct {
	existing  *scaleset.RunnerScaleSet
	lookupErr error

	lookups []lookup
	created []*scaleset.RunnerScaleSet
	updated map[int]*scaleset.RunnerScaleSet
}

type lookup struct {
	groupID int
	name    string
}

func (f *fakeScaleSets) GetRunnerScaleSet(_ context.Context, groupID int, name string) (*scaleset.RunnerScaleSet, error) {
	f.lookups = append(f.lookups, lookup{groupID, name})
	return f.existing, f.lookupErr
}

func (f *fakeScaleSets) CreateRunnerScaleSet(_ context.Context, set *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error) {
	f.created = append(f.created, set)
	return &scaleset.RunnerScaleSet{ID: 42, Name: set.Name}, nil
}

func (f *fakeScaleSets) UpdateRunnerScaleSet(_ context.Context, id int, set *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error) {
	if f.updated == nil {
		f.updated = map[int]*scaleset.RunnerScaleSet{}
	}
	f.updated[id] = set
	return set, nil
}

func labelNames(labels []scaleset.Label) []string {
	names := make([]string, len(labels))
	for i, label := range labels {
		names[i] = label.Name
	}
	return names
}

func testPool() config.Pool {
	return config.Pool{Name: "linux", Labels: []string{"gpu", "large"}}
}

func TestEnsureScaleSetCreatesWithPoolNameAndLabels(t *testing.T) {
	client := &fakeScaleSets{}

	id, err := EnsureScaleSet(t.Context(), client, testPool())
	if err != nil {
		t.Fatal(err)
	}

	if id != 42 {
		t.Errorf("scale set ID = %d, want the created one (42)", id)
	}
	if len(client.created) != 1 {
		t.Fatalf("created %d scale sets, want 1", len(client.created))
	}
	created := client.created[0]
	if created.Name != "linux" || created.RunnerGroupID != 1 {
		t.Errorf("created name %q in group %d, want linux in the default group", created.Name, created.RunnerGroupID)
	}
	if got, want := labelNames(created.Labels), []string{"linux", "gpu", "large"}; !slices.Equal(got, want) {
		t.Errorf("labels = %v, want %v", got, want)
	}
	if created.RunnerSetting.DisableUpdate {
		t.Error("runner updates are disabled, want them enabled")
	}
	if want := (lookup{1, "linux"}); !slices.Equal(client.lookups, []lookup{want}) {
		t.Errorf("lookups = %v, want %v", client.lookups, want)
	}
}

func TestEnsureScaleSetReusesExistingWithSameLabels(t *testing.T) {
	client := &fakeScaleSets{existing: &scaleset.RunnerScaleSet{
		ID: 7,
		Labels: []scaleset.Label{
			{Name: "large", Type: "User"},
			{Name: "linux", Type: "System"},
			{Name: "gpu", Type: "User"},
		},
	}}

	id, err := EnsureScaleSet(t.Context(), client, testPool())
	if err != nil {
		t.Fatal(err)
	}

	if id != 7 {
		t.Errorf("scale set ID = %d, want the existing one (7)", id)
	}
	if len(client.created) != 0 || len(client.updated) != 0 {
		t.Errorf("created %d and updated %d scale sets, want neither", len(client.created), len(client.updated))
	}
}

func TestEnsureScaleSetUpdatesDifferentLabels(t *testing.T) {
	client := &fakeScaleSets{existing: &scaleset.RunnerScaleSet{
		ID:            7,
		Name:          "linux",
		RunnerGroupID: 1,
		Labels:        []scaleset.Label{{Name: "linux"}, {Name: "gpu"}},
	}}

	id, err := EnsureScaleSet(t.Context(), client, testPool())
	if err != nil {
		t.Fatal(err)
	}

	if id != 7 {
		t.Errorf("scale set ID = %d, want 7", id)
	}
	if len(client.created) != 0 {
		t.Errorf("created %d scale sets, want none", len(client.created))
	}
	updated, ok := client.updated[7]
	if !ok {
		t.Fatal("scale set 7 was not updated")
	}
	if got, want := labelNames(updated.Labels), []string{"linux", "gpu", "large"}; !slices.Equal(got, want) {
		t.Errorf("updated labels = %v, want %v", got, want)
	}
	if updated.RunnerSetting.DisableUpdate {
		t.Error("runner updates are disabled, want them enabled")
	}
}

func TestEnsureScaleSetReturnsLookupError(t *testing.T) {
	lookupErr := errors.New("unauthorized")
	client := &fakeScaleSets{lookupErr: lookupErr}

	_, err := EnsureScaleSet(t.Context(), client, testPool())

	if !errors.Is(err, lookupErr) {
		t.Errorf("error = %v, want it to wrap %v", err, lookupErr)
	}
	if len(client.created) != 0 {
		t.Error("a scale set was created after a failed lookup")
	}
}

func TestEnsureScaleSetDropsDuplicateLabels(t *testing.T) {
	pool := config.Pool{Name: "linux", Labels: []string{"gpu", "linux", "gpu"}}

	created := &fakeScaleSets{}
	if _, err := EnsureScaleSet(t.Context(), created, pool); err != nil {
		t.Fatal(err)
	}
	if got, want := labelNames(created.created[0].Labels), []string{"linux", "gpu"}; !slices.Equal(got, want) {
		t.Errorf("created labels = %v, want %v", got, want)
	}

	existing := &fakeScaleSets{existing: &scaleset.RunnerScaleSet{
		ID:     7,
		Labels: []scaleset.Label{{Name: "linux"}, {Name: "gpu"}},
	}}
	if _, err := EnsureScaleSet(t.Context(), existing, pool); err != nil {
		t.Fatal(err)
	}
	if len(existing.updated) != 0 {
		t.Error("the scale set was updated although its labels match the deduplicated ones")
	}
}
