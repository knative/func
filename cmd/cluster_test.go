package cmd

import (
	"testing"

	"github.com/ory/viper"
)

// TestClusterCreate_Kafka ensures --kafka is off by default and turns on
// the Kafka install when set.
func TestClusterCreate_Kafka(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"default", nil, false},
		{"--kafka", []string{"--kafka"}, true},
		{"--kafka=false", []string{"--kafka=false"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)

			cmd := NewClusterCreateCmd()
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			if err := cmd.PreRunE(cmd, nil); err != nil {
				t.Fatal(err)
			}
			if got := newClusterCreateConfig().Kafka; got != tc.want {
				t.Errorf("Kafka = %v, want %v", got, tc.want)
			}
		})
	}
}
