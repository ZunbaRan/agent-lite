package artifact

import (
	"archive/zip"
	"bytes"
	"testing"
)

func TestDetectMIME(t *testing.T) {
	for _, tc := range []struct{ name, part, kind string }{
		{"table.XLSX", "xl/workbook.xml", "spreadsheetml.sheet"},
		{"doc.docx", "word/document.xml", "wordprocessingml.document"},
		{"slides.pptx", "ppt/presentation.xml", "presentationml.presentation"},
	} {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		f, err := w.Create(tc.part)
		check(t, err)
		_, err = f.Write([]byte("<part/>"))
		check(t, err)
		check(t, w.Close())
		want := "application/vnd.openxmlformats-officedocument." + tc.kind
		if got := DetectMIME(tc.name, buf.Bytes()); got != want {
			t.Errorf("%s: %s", tc.name, got)
		}
		if got := DetectMIME(tc.name, []byte("renamed")); got == want {
			t.Errorf("accepted text as %s", tc.name)
		}
		if tc.name != "doc.docx" && DetectMIME("renamed.docx", buf.Bytes()) != "application/zip" {
			t.Error("mismatched Office package")
		}
	}
	for name, want := range map[string]string{
		"a.csv": "text/csv; charset=utf-8", "note.md": "text/markdown; charset=utf-8", "note.markdown": "text/markdown; charset=utf-8",
		"a.HTML": "text/html; charset=utf-8", "a.htm": "text/html; charset=utf-8", "a.svg": "image/svg+xml", "a.pdf": "application/pdf", "a.json": "application/json", "a.JPG": "image/jpeg", "a.unknown": "text/plain; charset=utf-8",
	} {
		if got := DetectMIME(name, []byte("sample")); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
}
