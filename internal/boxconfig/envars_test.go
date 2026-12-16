package boxconfig

// envars.yaml: the box's named env entries, written whole by the API and read back as a map.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheEnvMapFile(t *testing.T) {
	const malformed = "stg: [not, a, map\n"
	cases := []struct {
		on      string // "": no file
		put     bool   // write an entry instead of loading
		wantErr bool   // an error naming the file
	}{
		{"", false, false},
		{malformed, false, true},
		// The file is left for a person to fix.
		{malformed, true, true},
	}
	for _, c := range cases {
		path := filepath.Join(t.TempDir(), "envars.yaml")
		if c.on != "" {
			if err := os.WriteFile(path, []byte(c.on), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		if c.put {
			err = PutEnvar(path, "prod", map[string]string{"API_URL": "https://api.example.com"})
			if raw, _ := os.ReadFile(path); string(raw) != c.on {
				t.Errorf("put over %q rewrote the file:\n%s", c.on, raw)
			}
		} else {
			var envs Envars
			if envs, err = LoadEnvars(path); err == nil && len(envs) != 0 {
				t.Errorf("load of %q = %v, want an empty map", c.on, envs)
			}
		}
		if (err != nil) != c.wantErr || (err != nil && !strings.Contains(err.Error(), path)) {
			t.Errorf("on %q, put %v: err = %v, want an error naming the file: %v", c.on, c.put, err, c.wantErr)
		}
	}
}
