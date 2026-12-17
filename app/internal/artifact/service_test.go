package artifact

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func service(t *testing.T, root string) *Service {
	t.Helper()
	s, err := Open(root)
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s
}
func create(t *testing.T, s *Service, text string) Artifact {
	t.Helper()
	a, err := s.Create(CreateInput{Kind: "text", Content: []byte(text), SessionID: "a", ProjectID: "p", Title: "说明 Ä"})
	check(t, err)
	return a
}
func update(t *testing.T, s *Service, a Artifact, text string) Artifact {
	t.Helper()
	b, err := s.Update(UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: a.HeadRevisionID, Content: []byte(text)})
	check(t, err)
	return b
}

// History, immutable blob reuse, filtered search and working state survive reopening.
func TestLifecycle(t *testing.T) {
	root := filepath.Join(t.TempDir(), "测试 ?#")
	s := service(t, root)
	a := create(t, s, "one\n二\n")
	_, err := s.Create(CreateInput{Title: a.Title, Kind: a.Kind, SessionID: "else", ProjectID: "p"})
	check(t, err)
	for _, filter := range []ListFilter{{SessionID: "a", Kind: "text", Query: "明 ä", ProjectID: "p"}, {SessionID: "a", Query: "%"}, {SessionID: "a", ProjectID: "other"}, {Kind: "image"}} {
		list, err := s.List(filter)
		check(t, err)
		if filter.Query == "明 ä" {
			if len(list) != 1 || list[0] != a {
				t.Fatalf("filter: %+v", list)
			}
		} else if len(list) > 0 {
			t.Fatalf("leaked results: %+v", list)
		}
	}
	check(t, s.Settle(a.ID))
	got, err := s.Get(a.ID)
	check(t, err)
	if got.State != Settled {
		t.Fatal(got)
	}
	check(t, s.Unsettle(a.ID))
	got, err = s.Get(a.ID)
	check(t, err)
	if got.State != Working {
		t.Fatal(got)
	}
	b := update(t, s, a, "one\n三🙂")
	diff, err := s.DiffRevisions(a.ID, a.HeadRevisionID, b.HeadRevisionID)
	check(t, err)
	if !strings.Contains(diff, "@@ -1,2 +1,2 @@\n one\n-二\n+三🙂\n\\ No newline") {
		t.Fatal(diff)
	}
	_, err = s.Restore(a.ID, a.HeadRevisionID, a.HeadRevisionID)
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatal(err)
	}
	c, err := s.Restore(a.ID, a.HeadRevisionID, b.HeadRevisionID)
	check(t, err)
	check(t, s.Close())
	s = service(t, root)
	versions, err := s.Versions(a.ID)
	check(t, err)
	if len(versions) != 3 || versions[0].ParentID != b.HeadRevisionID || versions[1].ParentID != a.HeadRevisionID ||
		versions[0].Number != 3 || versions[0].BlobHash != versions[2].BlobHash || versions[0].ID == versions[2].ID || versions[0].ID != c.HeadRevisionID {
		t.Fatal(versions)
	}
	raw, err := s.ReadContent(a.ID, b.HeadRevisionID)
	check(t, err)
	if string(raw) != "one\n三🙂" {
		t.Fatal(string(raw))
	}
	raw, err = s.ReadContent(a.ID)
	check(t, err)
	if string(raw) != "one\n二\n" {
		t.Fatal(string(raw))
	}
	check(t, s.Delete(a.ID))
	if _, err = s.Get(a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	check(t, s.Blobs.Verify(versions[0].BlobHash))
}

// Independent SQLite handles contend on the same parent, and only one can win.
func TestConcurrentCAS(t *testing.T) {
	root := t.TempDir()
	services := []*Service{service(t, root), service(t, root), service(t, root)}
	a := create(t, services[0], "zero")
	const count = 32
	results := make(chan error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			_, err := services[i%3].Update(UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: a.HeadRevisionID, Content: []byte(fmt.Sprint(i))})
			results <- err
		})
	}
	wg.Wait()
	close(results)
	winners := 0
	for e := range results {
		if e == nil {
			winners++
		} else if !errors.Is(e, ErrRevisionConflict) {
			t.Fatal(e)
		}
	}
	versions, err := services[0].Versions(a.ID)
	check(t, err)
	if winners != 1 || len(versions) != 2 {
		t.Fatal(winners, versions)
	}
}

// Missing CAS tokens and changed, missing or replaced working files reject the entire save.
func TestWorkingFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source")
	s := service(t, root)
	a, err := s.Create(CreateInput{WorkingPath: path, Content: []byte("abc")})
	check(t, err)
	_, err = s.Create(CreateInput{WorkingPath: path, Content: []byte("bad")})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatal(err)
	}
	_, err = s.Update(UpdateInput{ArtifactID: a.ID, Content: []byte("bad")})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatal(err)
	}
	b := update(t, s, a, "def")
	raw, err := os.ReadFile(path)
	check(t, err)
	if string(raw) != "def" {
		t.Fatal(string(raw))
	}
	check(t, os.WriteFile(path, []byte("xyz"), 0600))
	save := func() {
		_, e := s.Update(UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: b.HeadRevisionID, Content: []byte("ghi")})
		if !errors.Is(e, ErrRevisionConflict) {
			t.Fatal(e)
		}
	}
	save()
	raw, err = os.ReadFile(path)
	check(t, err)
	if string(raw) != "xyz" {
		t.Fatal("overwrote external edit")
	}
	check(t, os.Remove(path))
	save()
	versions, err := s.Versions(a.ID)
	check(t, err)
	if len(versions) != 2 {
		t.Fatal(versions)
	}
}

func testPNG(t *testing.T) []byte {
	im := image.NewRGBA(image.Rect(0, 0, 640, 320))
	im.Set(0, 0, color.Black)
	var b bytes.Buffer
	check(t, png.Encode(&b, im))
	return b.Bytes()
}

// Content-addressed reads detect corruption and all three thumbnails are cached on disk.
func TestBlobs(t *testing.T) {
	dir := t.TempDir()
	b := NewBlobStore(dir)
	data := testPNG(t)
	hash, err := b.Put(data)
	check(t, err)
	w, h, err := b.ImageSize(hash)
	check(t, err)
	if w != 640 || h != 320 {
		t.Fatal(w, h)
	}
	for _, size := range []int{128, 512, 1600} {
		jpg, err := b.Thumbnail(hash, size)
		check(t, err)
		cached, err := os.ReadFile(filepath.Join(dir, "thumbnails", fmt.Sprintf("%s_%d_v1.jpg", hash, size)))
		check(t, err)
		next, err := NewBlobStore(dir).Thumbnail(hash, size)
		check(t, err)
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpg))
		check(t, err)
		if !bytes.Equal(jpg, cached) || !bytes.Equal(jpg, next) || cfg.Width != min(640, size) || cfg.Height*2 != cfg.Width {
			t.Fatal(cfg)
		}
	}
	if _, err = NewBlobStore(dir, 3).Put(data); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
	if err = b.Delete(strings.Repeat("../", 22)); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	check(t, os.WriteFile(filepath.Join(dir, "blobs", "sha256", hash[:2], hash[2:]), []byte("bad"), 0600))
	if _, err = b.Read(hash); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
	if err = b.Verify(hash); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
	check(t, b.Delete(hash))
	if _, err = b.Thumbnail(hash, 128); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// Workspace boundaries hold for absolute paths, dot segments and escaping symlinks.
func TestWorkspaceAndFork(t *testing.T) {
	root := t.TempDir()
	s := service(t, t.TempDir())
	workspace := filepath.Join(root, "work")
	check(t, os.Mkdir(workspace, 0700))
	outside := filepath.Join(root, "secret")
	check(t, os.WriteFile(outside, []byte("secret"), 0600))
	check(t, os.Symlink("../secret", filepath.Join(workspace, "escape")))
	meta := DeliveryRecord{SessionID: "a", EntryID: "first", ToolCallID: "call"}
	for _, path := range []string{"../secret", outside, "escape", ".", "sub/../../secret", "..\\secret"} {
		if _, err := s.ImportWorkspaceFile(workspace, path, meta); err == nil {
			t.Fatal(path)
		}
	}
	name := filepath.Join(workspace, "test.png")
	check(t, os.WriteFile(name, testPNG(t), 0600))
	d, err := s.ImportWorkspaceFile(workspace, name, meta)
	check(t, err)
	if d.Kind != DeliveryImage || d.Width != 640 || d.Height != 320 || d.Name != "test.png" {
		t.Fatal(d)
	}
	meta.EntryID = "middle"
	_, err = s.ImportWorkspaceFile(workspace, "test.png", meta)
	check(t, err)
	a := create(t, s, "version")
	pinned, err := s.RecordDelivery(DeliveryRecord{SessionID: "a", EntryID: "middle", ArtifactID: a.ID, Kind: DeliveryArtifact})
	check(t, err)
	if pinned.RevisionID != a.HeadRevisionID {
		t.Fatal(pinned)
	}
	meta.EntryID = "last"
	_, err = s.ImportWorkspaceFile(workspace, name, meta)
	check(t, err)
	check(t, s.ForkDeliveries("a", "b", "middle"))
	check(t, s.HideDeliveriesAfter("a", []string{"first"}))
	check(t, s.Delete(a.ID))
	list, err := s.ListDeliveries("a")
	check(t, err)
	if len(list) != 1 || list[0].ID != d.ID {
		t.Fatal(list)
	}
	fork, err := s.ListDeliveries("b")
	check(t, err)
	if len(fork) != 3 || fork[0].ID == d.ID || fork[0].AssetID != d.AssetID || fork[2].AssetID != pinned.AssetID || fork[2].SessionID != "b" {
		t.Fatal(fork)
	}
	check(t, s.Blobs.Verify(fork[2].AssetID))
	for _, id := range []string{"a", "b", "a"} {
		check(t, s.RecordFileWrite(FileWriteRecord{SessionID: id, TurnID: "turn", Path: "f", AfterHash: d.AssetID, Op: "create"}))
	}
	writes, err := s.ListFileWrites("a")
	check(t, err)
	if len(writes) != 2 || writes[1].AfterHash != d.AssetID || writes[0].SessionID != "a" {
		t.Fatal(writes)
	}
}

// Empty inputs and widely spaced edits produce valid hunk positions and line counts.
func TestUnifiedHunks(t *testing.T) {
	s := service(t, t.TempDir())
	a := create(t, s, "")
	original := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\n"
	b := update(t, s, a, original)
	c := update(t, s, b, "a\nnew\nb\nc\nd\ne\nf\ng\nh\ni\nj\nend\n")
	for _, tc := range []struct {
		from, to Artifact
		hunks    []string
	}{
		{a, b, []string{"@@ -0,0 +1,11 @@"}},
		{b, a, []string{"@@ -1,11 +0,0 @@"}},
		{b, c, []string{"@@ -1,4 +1,5 @@", "@@ -8,4 +9,4 @@"}},
	} {
		d, err := s.DiffRevisions(a.ID, tc.from.HeadRevisionID, tc.to.HeadRevisionID)
		check(t, err)
		for _, h := range tc.hunks {
			if !strings.Contains(d, h) {
				t.Fatal(d)
			}
		}
	}
}
