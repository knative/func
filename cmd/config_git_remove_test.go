// Copyright © 2026 The Knative Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package cmd

import (
	"testing"

	"github.com/ory/viper"

	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
)

func TestConfigGitRemove_Path(t *testing.T) {
	for _, tc := range []string{"--path", "FUNC_PATH"} {
		t.Run(tc, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)

			current, target := FromTempDirectory(t), t.TempDir()
			const source = "https://example.com/repo.git"
			for _, root := range []string{current, target} {
				f := fn.Function{Name: "myfunc", Runtime: "go", Root: root}
				f.Build.Source.URL = source
				if _, err := fn.New().Init(f); err != nil {
					t.Fatal(err)
				}
			}

			args := []string{"--delete-local"}
			if tc == "--path" {
				t.Setenv("FUNC_PATH", current)
				args = append(args, "--path", target)
			} else {
				t.Setenv("FUNC_PATH", target)
			}
			cmd := NewConfigGitRemoveCmd(NewTestClient())
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			local, err := fn.NewFunction(current)
			if err != nil {
				t.Fatal(err)
			}
			if got := local.Build.Source.URL; got != source {
				t.Errorf("current function source URL = %q, want %q", got, source)
			}
			selected, err := fn.NewFunction(target)
			if err != nil {
				t.Fatal(err)
			}
			if got := selected.Build.Source.URL; got != "" {
				t.Errorf("selected function source URL = %q, want empty", got)
			}
		})
	}
}
