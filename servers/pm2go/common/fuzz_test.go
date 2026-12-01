package common

import (
	"os"
	"path/filepath"
	"testing"
)

// fuzzEcosystem writes data to a file with the given extension and loads it
// the way "pm2go start ecosystem.<ext>" does. Loading must never panic; a
// successful load has at least one app and every app has a working directory.
func fuzzEcosystem(f *testing.F, ext string, seeds ...string) {
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "ecosystem"+ext)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Skip(err)
		}
		for _, env := range []string{"", "production"} {
			apps, _, err := LoadEcosystemWarn(path, env)
			if err != nil {
				continue
			}
			if len(apps) == 0 {
				t.Fatalf("no error but no apps for %q", data)
			}
			for _, a := range apps {
				if a.Cwd == "" {
					t.Fatalf("app %q has no cwd for %q", a.Name, data)
				}
			}
		}
	})
}

func FuzzLoadEcosystemJSON(f *testing.F) {
	fuzzEcosystem(f, ".json",
		``, `{}`, `{"apps":[]}`, `null`, `[]`, `{"apps":null}`,
		`{"apps":[{"name":"web","script":"./server","args":["-p","80"],"env":{"A":"1"},"env_production":{"A":"2"}}]}`,
		`{"apps":[{"script":"x"},{"script":"x"}]}`,
		`{"apps":[{"name":"a","script":"s","cwd":"../up","instances":-3,"max_memory_restart":"1G","depends_on":["b","zzz"]},{"name":"b","script":"s"}]}`,
		`{"apps":[{"name":"a","script":"s","unknown_key":true,"watch":"yes","env":{"X":1}}]}`,
		`{"apps":[{"name":"a","script":"s","instances":1e99}]}`, `{"apps":[1,2,3]}`, `{"apps":[{"name":"`+"\xff"+`","script":"s"}]}`,
	)
}

func FuzzLoadEcosystemYAML(f *testing.F) {
	fuzzEcosystem(f, ".yaml",
		``, `apps: []`, `~`, `- a`, `apps:`, "apps:\n  - name: web\n    script: ./server\n    env:\n      A: 1\n    env_production:\n      A: 2\n",
		"apps:\n  - script: x\n  - script: x\n", "apps:\n  - name: &a web\n    script: *a\n", "a: &a [*a]\n",
		"apps:\n  - name: web\n    script: s\n    args: [\"-p\", 80, true, null]\n", "apps:\n\t- bad tab\n",
		"apps:\n  - name: a\n    script: s\n    depends_on: [b, b]\n  - {name: b, script: s}\n", "\xff\xfe", "? complex key\n: value\n",
		"apps:\n  - script: s\n    instances: .inf\n",
	)
}
