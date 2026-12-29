package server

import (
	"bytes"
	"io/fs"
	"regexp"
	"testing"
)

func TestStripComments(t *testing.T) {
	js := "// head\nconst u = 'http://x'; // kept\n\t// gone\r\nlet a;\n// end"
	if got, want := string(stripComments("a.js", []byte(js))), "\nconst u = 'http://x'; // kept\n\nlet a;\n"; got != want {
		t.Errorf("js: %q, want %q", got, want)
	}
	css := "/* a\n b */.x{color:red}/**/\n.y{/* c */top:0}"
	if got, want := string(stripComments("a.css", []byte(css))), ".x{color:red}\n.y{top:0}"; got != want {
		t.Errorf("css: %q, want %q", got, want)
	}
	if html := []byte("<!-- a -->// b"); !bytes.Equal(stripComments("dashboard.html", html), html) {
		t.Error("html changed")
	}

	// What a stylesheet's own strings hold is not looked at: none may open
	// a comment.
	inString := regexp.MustCompile(`"[^"\n]*/\*[^"\n]*"|'[^'\n]*/\*[^'\n]*'|url\([^)\n]*/\*`)
	files, err := fs.Glob(staticFS, "static/css/*.css")
	if err != nil || len(files) == 0 {
		t.Fatalf("no stylesheets: %v", err)
	}
	for _, f := range files {
		b, err := fs.ReadFile(staticFS, f)
		if err != nil {
			t.Fatal(err)
		}
		key := f[len("static/"):]
		if m := inString.Find(stripComments(key, b)); m != nil {
			t.Errorf("%s: /* inside a string: %s", f, m)
		}
		if bytes.Count(b, []byte("/*")) != bytes.Count(b, []byte("*/")) {
			t.Errorf("%s: comments do not pair", f)
		}
		if bytes.Count(stripComments(key, b), []byte{'{'}) != bytes.Count(stripComments(key, b), []byte{'}'}) {
			t.Errorf("%s: braces do not pair once stripped", f)
		}
	}
}
