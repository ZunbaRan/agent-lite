package artifact

import (
	"archive/zip"
	"bytes"
	"net/http"
	"path/filepath"
	"strings"
)

// DetectMIME keeps file imports consistent across chat and the workspace.
// Check the OOXML package's main part without decompressing untrusted data.
func DetectMIME(filename string, data []byte) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".xlsx", ".docx", ".pptx":
		part, kind := "xl/workbook.xml", "spreadsheetml.sheet"
		switch ext {
		case ".docx":
			part, kind = "word/document.xml", "wordprocessingml.document"
		case ".pptx":
			part, kind = "ppt/presentation.xml", "presentationml.presentation"
		}
		if z, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err == nil {
			for _, f := range z.File {
				if f.Name == part && !f.FileInfo().IsDir() {
					return "application/vnd.openxmlformats-officedocument." + kind
				}
			}
		}
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".pdf":
		return "application/pdf"
	case ".json":
		return "application/json"
	case ".png":
		return "image/png"
	case ".jpeg", ".jpg", ".jpe":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	case ".tif", ".tiff":
		return "image/tiff"
	case ".ico":
		return "image/x-icon"
	case ".avif":
		return "image/avif"
	case ".heic":
		return "image/heic"
	case ".heif":
		return "image/heif"
	}
	return http.DetectContentType(data)
}
