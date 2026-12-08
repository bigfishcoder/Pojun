package docpreview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckPDFMagic pins the guard that stops Ghostscript from chewing on
// non-PDF bytes. Real incident: a worker saved a fetched PHP file as
// qa_i82.pdf; Ghostscript emitted a screenful of
// "Syntax Error (2): Illegal character <3f> in hex string" (<3f>/<70>/<68>
// spell "<?ph") and burned a process per retry.
func TestCheckPDFMagic(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if err := checkPDFMagic(write("ok.pdf", "%PDF-1.7\n%\xe2\xe3\xcf\xd3\n1 0 obj\n")); err != nil {
		t.Errorf("real PDF rejected: %v", err)
	}

	cases := []struct{ name, body, want string }{
		{"php.pdf", "<?php\nnamespace app\\index;\n", "PHP 源码"},
		{"html.pdf", "<!DOCTYPE html><html><body>x</body></html>", "HTML"},
		{"xml.pdf", "<?xml version=\"1.0\"?><root/>", "XML"},
		{"bin.pdf", "\x00\x01\x02\x03", "未知"},
	}
	for _, c := range cases {
		err := checkPDFMagic(write(c.name, c.body))
		if err == nil {
			t.Errorf("%s: expected rejection, got nil", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error should name the content as %q, got %v", c.name, c.want, err)
		}
	}
}
