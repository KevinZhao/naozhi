package ccassets

import (
	"path/filepath"
	"testing"
)

func TestReadFrontmatter_BlockDescription(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]fmMeta{
		"name: a\ndescription: |\n  hello\n  world\n":                   {"a", "hello world"},
		"description: >-\n  hello\n\n  world\nname: a\n":                {"a", "hello world"},
		"description: |2-\r\n\thello: x\r\nname: a\r\n":                 {"a", "hello: x"},
		"description: |\nname: a\n":                                     {"a", ""},
		"description: hello | world\nmetadata:\n  description: other\n": {"", "hello | world"},
	} {
		path := filepath.Join(t.TempDir(), "SKILL.md")
		writeFile(t, path, "---\n"+in+"---\n# body\n")
		if got, err := readFrontmatter(path); err != nil || got != want {
			t.Errorf("%q = %+v, %v, want %+v", in, got, err, want)
		}
	}
}
