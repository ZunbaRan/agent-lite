package strictoffice

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "…"
}

// DocxAnnotationInput describes one native Word paper-margin contextual balloon comment
// to be inserted losslessly into `word/comments.xml` + `word/document.xml`.
type DocxAnnotationInput struct {
	AnchorQuote string `json:"anchor_quote,omitempty"`
	ParaIndex   int    `json:"para_index,omitempty"` // 1-based non-empty paragraph index fallback
	Author      string `json:"author,omitempty"`
	Text        string `json:"text"`
}

var (
	docxCommentIDAttrRe = regexp.MustCompile(`w:id="(\d+)"`)
	docxRelIDAttrRe     = regexp.MustCompile(`Id="rId(\d+)"`)
	docxParaBlockRe     = regexp.MustCompile(`(?s)<w:p(?:\s[^>]*)?>.*?</w:p>`)
	docxParaOpenTagRe   = regexp.MustCompile(`^<w:p(?:\s[^>]*)?>`)
	docxPPrTagRe        = regexp.MustCompile(`(?s)^(<w:p(?:\s[^>]*)?>\s*<w:pPr>.*?</w:pPr>)`)
)

func xmlEscapeText(s string) string {
	repl := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return repl.Replace(s)
}

func plainTextFromParaXML(paraXML string) string {
	var out strings.Builder
	rem := paraXML
	for {
		idx := strings.Index(rem, "<w:t")
		if idx < 0 {
			break
		}
		rem = rem[idx:]
		gt := strings.IndexByte(rem, '>')
		if gt < 0 {
			break
		}
		rem = rem[gt+1:]
		end := strings.Index(rem, "</w:t>")
		if end < 0 {
			break
		}
		seg := rem[:end]
		seg = strings.ReplaceAll(seg, "&lt;", "<")
		seg = strings.ReplaceAll(seg, "&gt;", ">")
		seg = strings.ReplaceAll(seg, "&quot;", `"`)
		seg = strings.ReplaceAll(seg, "&apos;", "'")
		seg = strings.ReplaceAll(seg, "&amp;", "&")
		out.WriteString(seg)
		rem = rem[end+len("</w:t>"):]
	}
	return strings.TrimSpace(out.String())
}

// AppendDocxNativeComments appends native Word contextual balloon comments (`word/comments.xml`)
// and `<w:commentRangeStart/>` / `<w:commentRangeEnd/>` / `<w:commentReference/>` anchors in
// `word/document.xml`, copying every other OOXML entry byte-for-byte without loss.
func AppendDocxNativeComments(docxBytes []byte, annotations []DocxAnnotationInput) ([]byte, []string, error) {
	if len(annotations) == 0 {
		return nil, nil, errors.New("annotations list cannot be empty")
	}
	zr, err := zip.NewReader(bytes.NewReader(docxBytes), int64(len(docxBytes)))
	if err != nil {
		return nil, nil, fmt.Errorf("open docx zip: %w", err)
	}

	parts := make(map[string][]byte, len(zr.File))
	order := make([]string, 0, len(zr.File))
	for _, f := range zr.File {
		rc, oErr := f.Open()
		if oErr != nil {
			return nil, nil, oErr
		}
		raw, rErr := io.ReadAll(rc)
		_ = rc.Close()
		if rErr != nil {
			return nil, nil, rErr
		}
		parts[f.Name] = raw
		order = append(order, f.Name)
	}

	docXMLBytes, ok := parts["word/document.xml"]
	if !ok {
		return nil, nil, errors.New("word/document.xml not found in .docx")
	}
	docXML := string(docXMLBytes)
	commentsXML := string(parts["word/comments.xml"])

	maxID := 0
	for _, src := range []string{docXML, commentsXML} {
		for _, m := range docxCommentIDAttrRe.FindAllStringSubmatch(src, -1) {
			if len(m) > 1 {
				if v, pErr := strconv.Atoi(m[1]); pErr == nil && v > maxID {
					maxID = v
				}
			}
		}
	}

	nowISO := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	var newCommentBlocks strings.Builder
	var addedIDs []string

	// Anchor each annotation onto its matching <w:p> paragraph in word/document.xml
	for _, in := range annotations {
		text := strings.TrimSpace(in.Text)
		if text == "" {
			continue
		}
		author := strings.TrimSpace(in.Author)
		if author == "" {
			author = "Agent Lite"
		}
		maxID++
		cid := strconv.Itoa(maxID)
		addedIDs = append(addedIDs, cid)

		// Build <w:comment> entry (multi-line supported)
		fmt.Fprintf(&newCommentBlocks, `<w:comment w:id="%s" w:author="%s" w:date="%s" w:initials="AI">`,
			cid, xmlEscapeText(author), nowISO)
		for _, ln := range strings.Split(text, "\n") {
			fmt.Fprintf(&newCommentBlocks, `<w:p><w:r><w:t xml:space="preserve">%s</w:t></w:r></w:p>`, xmlEscapeText(ln))
		}
		newCommentBlocks.WriteString(`</w:comment>`)

		// Locate target <w:p> in word/document.xml by AnchorQuote (substring) or 1-based non-empty ParaIndex
		quote := strings.TrimSpace(in.AnchorQuote)
		matches := docxParaBlockRe.FindAllStringIndex(docXML, -1)
		targetIdx := -1
		nonEmptySeq := 0
		var firstNonEmpty int = -1
		for idx, span := range matches {
			pBlock := docXML[span[0]:span[1]]
			// Skip paragraphs that contain nested paragraphs (e.g. shapes/textboxes) if outer match swallowed inner
			if strings.Count(pBlock, "<w:p>") + strings.Count(pBlock, "<w:p ") > 1 {
				continue
			}
			plain := plainTextFromParaXML(pBlock)
			if plain != "" {
				nonEmptySeq++
				if firstNonEmpty < 0 {
					firstNonEmpty = idx
				}
			}
			if quote != "" && plain != "" && strings.Contains(strings.ToLower(plain), strings.ToLower(quote)) {
				targetIdx = idx
				break
			}
			if quote == "" && in.ParaIndex > 0 && nonEmptySeq == in.ParaIndex {
				targetIdx = idx
				break
			}
		}
		if targetIdx < 0 && in.ParaIndex > 0 {
			// Fallback if quote didn't exact-match due to XML split runs or formatting
			nonEmptySeq = 0
			for idx, span := range matches {
				pBlock := docXML[span[0]:span[1]]
				if strings.Count(pBlock, "<w:p>") + strings.Count(pBlock, "<w:p ") > 1 {
					continue
				}
				if plainTextFromParaXML(pBlock) != "" {
					nonEmptySeq++
					if nonEmptySeq == in.ParaIndex {
						targetIdx = idx
						break
					}
				}
			}
		}
		if targetIdx < 0 {
			targetIdx = firstNonEmpty
		}
		if targetIdx >= 0 && targetIdx < len(matches) {
			span := matches[targetIdx]
			pBlock := docXML[span[0]:span[1]]
			startMarker := fmt.Sprintf(`<w:commentRangeStart w:id="%s"/>`, cid)
			endMarker := fmt.Sprintf(`<w:commentRangeEnd w:id="%s"/><w:r><w:rPr><w:rStyle w:val="CommentReference"/></w:rPr><w:commentReference w:id="%s"/></w:r>`, cid, cid)

			var wrapped string
			if ppr := docxPPrTagRe.FindStringIndex(pBlock); ppr != nil {
				wrapped = pBlock[:ppr[1]] + startMarker + pBlock[ppr[1]:len(pBlock)-len("</w:p>")] + endMarker + "</w:p>"
			} else if op := docxParaOpenTagRe.FindStringIndex(pBlock); op != nil {
				wrapped = pBlock[:op[1]] + startMarker + pBlock[op[1]:len(pBlock)-len("</w:p>")] + endMarker + "</w:p>"
			} else {
				wrapped = pBlock
			}
			docXML = docXML[:span[0]] + wrapped + docXML[span[1]:]
		}
	}

	if len(addedIDs) == 0 {
		return nil, nil, errors.New("no non-empty annotations provided")
	}

	parts["word/document.xml"] = []byte(docXML)

	if strings.TrimSpace(commentsXML) == "" {
		commentsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<w:comments xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
			newCommentBlocks.String() +
			`</w:comments>`
		order = append(order, "word/comments.xml")
	} else if closeIdx := strings.LastIndex(commentsXML, "</w:comments>"); closeIdx >= 0 {
		commentsXML = commentsXML[:closeIdx] + newCommentBlocks.String() + commentsXML[closeIdx:]
	} else {
		return nil, nil, errors.New("malformed existing word/comments.xml")
	}
	parts["word/comments.xml"] = []byte(commentsXML)

	// Ensure [Content_Types].xml declares /word/comments.xml
	if ctBytes, hasCT := parts["[Content_Types].xml"]; hasCT {
		ct := string(ctBytes)
		if !strings.Contains(ct, "/word/comments.xml") {
			override := `<Override PartName="/word/comments.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.comments+xml"/>`
			if idx := strings.LastIndex(ct, "</Types>"); idx >= 0 {
				ct = ct[:idx] + override + ct[idx:]
				parts["[Content_Types].xml"] = []byte(ct)
			}
		}
	}

	// Ensure word/_rels/document.xml.rels declares comments.xml relationship
	const relName = "word/_rels/document.xml.rels"
	const commentsRelType = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/comments"
	if relBytes, hasRel := parts[relName]; hasRel {
		relXML := string(relBytes)
		if !strings.Contains(relXML, commentsRelType) {
			maxRel := 10
			for _, m := range docxRelIDAttrRe.FindAllStringSubmatch(relXML, -1) {
				if len(m) > 1 {
					if v, pErr := strconv.Atoi(m[1]); pErr == nil && v > maxRel {
						maxRel = v
					}
				}
			}
			newRel := fmt.Sprintf(`<Relationship Id="rId%d" Type="%s" Target="comments.xml"/>`, maxRel+1, commentsRelType)
			if idx := strings.LastIndex(relXML, "</Relationships>"); idx >= 0 {
				relXML = relXML[:idx] + newRel + relXML[idx:]
				parts[relName] = []byte(relXML)
			}
		}
	} else {
		parts[relName] = []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="` + commentsRelType + `" Target="comments.xml"/>` +
			`</Relationships>`)
		order = append(order, relName)
	}

	var outBuf bytes.Buffer
	zw := zip.NewWriter(&outBuf)
	written := map[string]bool{}
	for _, name := range order {
		if written[name] {
			continue
		}
		written[name] = true
		data, exists := parts[name]
		if !exists {
			continue
		}
		w, cErr := zw.Create(name)
		if cErr != nil {
			return nil, nil, cErr
		}
		if _, wErr := w.Write(data); wErr != nil {
			return nil, nil, wErr
		}
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	return outBuf.Bytes(), addedIDs, nil
}
