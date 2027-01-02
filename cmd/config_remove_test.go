package cmd

import (
	"testing"

	fn "knative.dev/func/pkg/functions"
)

type emptyLoaderSaver struct{}

func (emptyLoaderSaver) Load(string) (fn.Function, error) { return fn.Function{}, nil }
func (emptyLoaderSaver) Save(fn.Function) error           { return nil }

// TestConfigRemove_UnknownName ensures removing a name which is not
// configured is reported, as it is for volumes.
func TestConfigRemove_UnknownName(t *testing.T) {
	for _, cmd := range []string{"envs", "labels"} {
		c := NewConfigLabelsCmd(emptyLoaderSaver{})
		if cmd == "envs" {
			c = NewConfigEnvsCmd(emptyLoaderSaver{})
		}
		c.SetArgs([]string{"remove", "--name", "NOPE"})
		if err := c.Execute(); err == nil {
			t.Errorf("%s remove: expected an error for an unknown name", cmd)
		}
	}
}
