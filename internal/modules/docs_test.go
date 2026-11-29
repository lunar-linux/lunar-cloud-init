package modules

import (
	"flag"
	"os"
	"testing"
)

var update = flag.Bool("update", false, "rewrite docs/supported-keys.md")

func TestSupportedKeysDoc(t *testing.T) {
	for _, m := range All {
		for _, k := range m.Keys {
			if keyDocs[k] == "" {
				t.Errorf("key %q (module %s) has no description in keyDocs", k, m.Name)
			}
		}
	}
	const p = "../../docs/supported-keys.md"
	got := SupportedKeysMarkdown()
	if *update {
		os.MkdirAll("../../docs", 0o755)
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil || string(want) != got {
		t.Fatalf("%s is out of date; run: go test ./internal/modules -update", p)
	}
}
