package filestore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRejectsUnsafePaths(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.Root(), "experiments", "1")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		rel     string
		wantErr error
	}{
		{"", ErrFileNotFound},
		{"../x", ErrUnsafePath},
		{"/etc/passwd", ErrUnsafePath},
		{"a/../../x", ErrUnsafePath},
		{"experiments/1/missing", ErrFileNotFound},
	}
	for _, tc := range cases {
		f, _, err := store.Open(tc.rel)
		if f != nil {
			f.Close()
		}
		if !errors.Is(err, tc.wantErr) {
			t.Fatalf("Open(%q) 错误=%v，期望 %v", tc.rel, err, tc.wantErr)
		}
	}

	f, info, err := store.Open("experiments/1/a.bin")
	if err != nil {
		t.Fatalf("合法路径应可读: %v", err)
	}
	defer f.Close()
	if info.Size() != 2 {
		t.Fatalf("文件大小不正确: %d", info.Size())
	}
}

func TestContentDispositionRFC5987(t *testing.T) {
	got := ContentDisposition("a b=中;x.txt", false)
	want := "attachment; filename*=UTF-8''a%20b%3D%E4%B8%AD%3Bx.txt"
	if got != want {
		t.Fatalf("Content-Disposition 编码不正确:\n got %q\nwant %q", got, want)
	}
	if strings.ContainsAny(ContentDisposition("x\r\ny", true), "\r\n") {
		t.Fatal("Content-Disposition 不得包含裸 CR/LF")
	}
	if inline := ContentDisposition("a.pdf", true); !strings.HasPrefix(inline, "inline; ") {
		t.Fatalf("inline 前缀不正确: %q", inline)
	}
}

func TestPublishReusesSameContent(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("%PDF-1.4 test body")
	save := func() *Saved {
		saved, err := store.SaveTemp(bytes.NewReader(content), 1<<20, ".pdf", [][]byte{[]byte("%PDF-")})
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	first := save()
	rel1, err := store.Publish(7, first)
	if err != nil {
		t.Fatal(err)
	}
	second := save()
	rel2, err := store.Publish(7, second)
	if err != nil {
		t.Fatal(err)
	}
	if rel1 != rel2 {
		t.Fatalf("相同内容应复用路径: %q != %q", rel1, rel2)
	}
	if _, err := os.Stat(second.TempPath); !os.IsNotExist(err) {
		t.Fatalf("复用时应删除临时文件，stat err=%v", err)
	}
	abs := filepath.Join(store.Root(), rel1)
	raw, err := os.ReadFile(abs)
	if err != nil || !bytes.Equal(raw, content) {
		t.Fatalf("发布后文件内容不一致: err=%v", err)
	}
}

func TestSaveTempValidatesMagicAndSize(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveTemp(strings.NewReader("not pdf"), 1<<20, ".pdf", [][]byte{[]byte("%PDF-")}); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("坏魔数应返回 ErrUnsupportedFormat，得到 %v", err)
	}
	if _, err := store.SaveTemp(bytes.NewReader([]byte("%PDF-")), 3, ".pdf", [][]byte{[]byte("%PDF-")}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超限应返回 ErrTooLarge，得到 %v", err)
	}
}
