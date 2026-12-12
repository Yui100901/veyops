package tasklog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOffsetAndCleanup(t *testing.T) {
	dir := t.TempDir()
	id := "00000000-0000-4000-8000-000000000001"
	key := "logs/1970/01/" + id + ".log"
	text := strings.Repeat("a", Window-1) + "中文\n"
	for _, server := range []string{"", id} {
		if _, e := Append(dir, key, server, []byte(text)); e != nil {
			t.Fatal(e)
		}
	}
	a, e := Read(dir, key, "", 0, true)
	if e != nil || a.Next != Window-1 {
		t.Fatal(a.Next, e)
	}
	b, e := Read(dir, key, "", a.Next, true)
	if e != nil || a.Content+b.Content != text {
		t.Fatal(b, e)
	}
	unrelated := filepath.Join(dir, key+".targets", "notes")
	if e = os.WriteFile(unrelated, []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = Remove(dir, id, key, 0); e == nil {
		t.Fatal("accepted foreign directory contents")
	}
	if e = os.Remove(unrelated); e != nil {
		t.Fatal(e)
	}
	archive := filepath.Join(dir, key+".image.tar.gz")
	if e = os.WriteFile(archive+".part", []byte("archive"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Link(archive+".part", archive); e != nil {
		t.Fatal(e)
	}
	if e = Remove(dir, id, key, 0); e != nil {
		t.Fatal(e)
	}
	if e = Remove(dir, id, key, 0); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{archive, archive + ".part"} {
		if _, e = os.Lstat(name); !os.IsNotExist(e) {
			t.Fatal("archive retained", e)
		}
	}
	if e = os.Symlink(filepath.Join(dir, "other"), filepath.Join(dir, key)); e != nil {
		t.Fatal(e)
	}
	if _, e = Read(dir, key, "", 0, true); e == nil {
		t.Fatal("followed symlink")
	}
}

func TestLiveOffsetWaitsForCompleteCharacter(t *testing.T) {
	dir := t.TempDir()
	key := "logs/live.log"
	for _, server := range []string{"", "00000000-0000-4000-8000-000000000001"} {
		appendBytes := func(b []byte) {
			t.Helper()
			if _, err := Append(dir, key, server, b); err != nil {
				t.Fatal(err)
			}
		}
		check := func(offset int64, complete bool, text string, next int64) {
			t.Helper()
			chunk, err := Read(dir, key, server, offset, complete)
			if err != nil || chunk != (Chunk{Content: text, Next: next}) {
				t.Fatalf("offset %d: got %+v, %v", offset, chunk, err)
			}
		}
		word := []byte("行")
		appendBytes(append([]byte("ok "), word[:1]...))
		check(0, false, "ok ", 3)
		check(3, false, "", 3)
		appendBytes(word[1:])
		check(3, false, "行", 6)
		appendBytes(word[:1])
		check(6, true, "�", 7)
	}
}

func TestTargetWritersShareAggregateOffsets(t *testing.T) {
	dir := t.TempDir()
	const key = "logs/2026/12/shared.log"
	const a = "00000000-0000-4000-8000-000000000001"
	const b = "00000000-0000-4000-8000-000000000002"
	open := func(id string) *TargetWriter {
		t.Helper()
		writer, err := OpenTargetWriter(dir, key, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := writer.Close(); err != nil {
				t.Error(err)
			}
		})
		return writer
	}
	first, second := open(a), open(b)
	for i, w := range []*TargetWriter{first, second, first} {
		offset, err := w.Append([]byte("行"))
		if err != nil || offset != int64((i+1)*len("行")) {
			t.Fatalf("append %d: offset=%d, err=%v", i, offset, err)
		}
	}
	for id, want := range map[string]string{"": "行行行", a: "行行", b: "行"} {
		chunk, err := Read(dir, key, id, 0, false)
		if err != nil || chunk.Content != want || chunk.Next != int64(len(want)) {
			t.Fatalf("read %q: %+v, %v", id, chunk, err)
		}
	}
}
