package strictoffice

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"

	"agentlite/internal/lanhub"
)

func buildTestDocx(t *testing.T, docXML string, commentsXML string, commentsExtXML string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	add("word/document.xml", docXML)
	if commentsXML != "" {
		add("word/comments.xml", commentsXML)
	}
	if commentsExtXML != "" {
		add("word/commentsExtended.xml", commentsExtXML)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestDocxParseAndProgressiveDeltaSync(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()
	store, err := NewStore(t.TempDir(), hub, "Host")
	if err != nil {
		t.Fatal(err)
	}

	v1Doc := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>1. Definitions</w:t></w:r></w:p>
    <w:p>
      <w:commentRangeStart w:id="1"/>
      <w:r><w:t>1.1 Delivery shall occur within 60 days.</w:t></w:r>
      <w:commentRangeEnd w:id="1"/>
      <w:r><w:commentReference w:id="1"/></w:r>
    </w:p>
    <w:p><w:r><w:t>1.2 Governing law shall be Singapore.</w:t></w:r></w:p>
  </w:body>
</w:document>`
	v1Comments := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:comments xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:w14="http://schemas.microsoft.com/office/word/2010/wordml">
  <w:comment w:id="1" w:author="Buyer Counsel" w:date="2026-12-20T10:00:00Z">
    <w:p w14:paraId="AAAA1111"><w:r><w:t>Please tighten delivery window.</w:t></w:r></w:p>
  </w:comment>
</w:comments>`
	v1Ext := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w15:commentsEx xmlns:w15="http://schemas.microsoft.com/office/word/2012/wordml">
  <w15:commentEx w15:paraId="AAAA1111" w15:done="0"/>
</w15:commentsEx>`

	rawV1 := buildTestDocx(t, v1Doc, v1Comments, v1Ext)
	rec, err := store.PutFile("supply_contract.docx", rawV1, "Alice")
	if err != nil {
		t.Fatalf("PutFile v1: %v", err)
	}

	// Reader "main" acknowledges v1 baseline
	store.SetWatermark(rec.ID, "main", rec.Version, rec.CommentSeq)

	// 1. Check when nothing changed -> CLEAN
	chkClean, err := CheckFileChanges(store, rec.ID, -1, -1, "main")
	if err != nil {
		t.Fatalf("CheckFileChanges clean: %v", err)
	}
	if chkClean.Status != "CLEAN" || !strings.HasPrefix(chkClean.SummaryLine, "CLEAN") {
		t.Fatalf("expected CLEAN, got %+v", chkClean)
	}

	// 2. Add an internal LAN comment + threaded reply
	th, err := store.AddCommentThread(rec.ID, "Alice", "human", CommentLocator{
		Surface: "docs",
		Quote:   "Delivery shall occur within 60 days.",
	}, "@Agent 请把交货期改成 45 天并加批注")
	if err != nil {
		t.Fatalf("AddCommentThread: %v", err)
	}
	if _, _, err := store.AddCommentReply(rec.ID, th.ID, "Agent", "agent", "已修改正文并添加正式批注（v2）。", true, 2); err != nil {
		t.Fatalf("AddCommentReply: %v", err)
	}

	// 3. Save v2 with Track Changes in paragraph 2, modified comment #1, and new comment #2
	v2Doc := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>1. Definitions</w:t></w:r></w:p>
    <w:p>
      <w:commentRangeStart w:id="1"/>
      <w:r><w:t>1.1 Delivery shall occur within </w:t></w:r>
      <w:del w:author="Lawrence (AI)"><w:r><w:delText>60</w:delText></w:r></w:del>
      <w:ins w:author="Lawrence (AI)"><w:r><w:t>45</w:t></w:r></w:ins>
      <w:r><w:t> days.</w:t></w:r>
      <w:commentRangeEnd w:id="1"/>
      <w:r><w:commentReference w:id="1"/></w:r>
    </w:p>
    <w:p>
      <w:commentRangeStart w:id="2"/>
      <w:r><w:t>1.2 Governing law shall be Singapore.</w:t></w:r>
      <w:commentRangeEnd w:id="2"/>
      <w:r><w:commentReference w:id="2"/></w:r>
    </w:p>
  </w:body>
</w:document>`
	v2Comments := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:comments xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:w14="http://schemas.microsoft.com/office/word/2010/wordml">
  <w:comment w:id="1" w:author="Buyer Counsel" w:date="2026-12-20T10:00:00Z">
    <w:p w14:paraId="AAAA1111"><w:r><w:t>Please tighten delivery window to 45 days.</w:t></w:r></w:p>
  </w:comment>
  <w:comment w:id="2" w:author="Lawrence (AI)" w:date="2026-12-21T10:00:00Z">
    <w:p w14:paraId="BBBB2222"><w:r><w:t>Confirmed Singapore governing law aligns with buyer position.</w:t></w:r></w:p>
  </w:comment>
</w:comments>`
	v2Ext := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w15:commentsEx xmlns:w15="http://schemas.microsoft.com/office/word/2012/wordml">
  <w15:commentEx w15:paraId="AAAA1111" w15:done="1"/>
  <w15:commentEx w15:paraId="BBBB2222" w15:done="0"/>
</w15:commentsEx>`

	rawV2 := buildTestDocx(t, v2Doc, v2Comments, v2Ext)
	if _, err := store.SaveBytes(rec.ID, rawV2, "✦ Agent"); err != nil {
		t.Fatalf("SaveBytes v2: %v", err)
	}

	// 4. Layer 1: Check for reader "main" -> DIRTY with exact counts
	chkDirty, err := CheckFileChanges(store, rec.ID, -1, -1, "main")
	if err != nil {
		t.Fatalf("CheckFileChanges dirty: %v", err)
	}
	if chkDirty.Status != "DIRTY" {
		t.Fatalf("expected DIRTY, got %+v", chkDirty)
	}
	if chkDirty.InternalComments != 1 || chkDirty.DocxCommentsAdded != 1 || chkDirty.DocxCommentsEdited != 1 || chkDirty.BodyParasChanged != 1 {
		t.Fatalf("unexpected dirty counts: %+v", chkDirty)
	}

	// 5. Layer 2: Selective delta with --mark-read advances ONLY reader "main", not reader "other"
	delta, err := BuildFileDelta(store, rec.ID, -1, -1, "main", "all", true)
	if err != nil {
		t.Fatalf("BuildFileDelta: %v", err)
	}
	if !delta.MarkedRead || len(delta.InternalComments) != 1 || len(delta.DocxCommentsAdded) != 1 || len(delta.BodyChanges) != 1 {
		t.Fatalf("unexpected delta payload: %+v", delta)
	}
	if delta.BodyChanges[0].ParaIndex != 2 || !strings.Contains(delta.BodyChanges[0].NewText, "45 days") {
		t.Fatalf("unexpected body diff: %+v", delta.BodyChanges[0])
	}
	if len(delta.BodyChanges[0].Ins) != 1 || delta.BodyChanges[0].Ins[0].Text != "45" || len(delta.BodyChanges[0].Del) != 1 || delta.BodyChanges[0].Del[0].Text != "60" {
		t.Fatalf("expected tracked ins=45 del=60, got %+v", delta.BodyChanges[0])
	}
	if delta.DocxCommentsAdded[0].AnchorQuote != "1.2 Governing law shall be Singapore." {
		t.Fatalf("unexpected added comment anchor quote: %q", delta.DocxCommentsAdded[0].AnchorQuote)
	}

	// Reader "main" is now CLEAN, while independent reader "other" is still DIRTY
	chkAfterMain, _ := CheckFileChanges(store, rec.ID, -1, -1, "main")
	chkOther, _ := CheckFileChanges(store, rec.ID, -1, -1, "other")
	if chkAfterMain.Status != "CLEAN" {
		t.Fatalf("expected main to be CLEAN after mark_read, got %+v", chkAfterMain)
	}
	if chkOther.Status != "DIRTY" {
		t.Fatalf("expected independent reader 'other' to stay DIRTY, got %+v", chkOther)
	}

	// 6. Layer 3: Targeted inspect by keyword
	insp, err := InspectFile(store, rec.ID, "Singapore", 0, 0, true, true)
	if err != nil {
		t.Fatalf("InspectFile: %v", err)
	}
	if len(insp.Paragraphs) < 1 || len(insp.DocxComments) != 1 {
		t.Fatalf("unexpected inspect output: %+v", insp)
	}
}
