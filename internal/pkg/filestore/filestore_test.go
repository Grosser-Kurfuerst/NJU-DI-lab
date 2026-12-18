package filestore

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

func saveTemp(t *testing.T, store *Store, content string) *Saved {
	t.Helper()
	saved, err := store.SaveTemp(strings.NewReader(content), 1<<20, ".txt", nil)
	if err != nil {
		t.Fatalf("写入临时文件失败: %v", err)
	}
	return saved
}

func TestPublishSubmissionFileNeverOverwrites(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 3}
	rel, err := store.PublishSubmissionFile(dir, saveTemp(t, store, "report"), "report.pdf")
	if err != nil {
		t.Fatalf("发布提交文件失败: %v", err)
	}
	if rel != filepath.Join("submissions", "1", "2", "3", "report.pdf") {
		t.Fatalf("提交文件路径不正确: %q", rel)
	}
	f, _, err := store.Open(rel)
	if err != nil {
		t.Fatalf("读取已发布提交文件失败: %v", err)
	}
	f.Close()

	if _, err := store.PublishSubmissionFile(dir, saveTemp(t, store, "again"), "report.pdf"); err == nil {
		t.Fatal("同一提交目录内不得覆盖既有文件")
	}

	// 删除整个提交目录。
	if err := store.CleanupSubmission(dir); err != nil {
		t.Fatalf("清理提交目录失败: %v", err)
	}
	if _, _, err := store.Open(rel); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("提交目录应被删除，实际 err=%v", err)
	}
	if err := store.CleanupSubmission(SubmissionDir{}); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("非法提交目录应拒绝，实际 %v", err)
	}
}

func TestSweepOrphanTempAndSubmissions(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stale := saveTemp(t, store, "stale")
	fresh := saveTemp(t, store, "fresh")
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale.TempPath, old, old); err != nil {
		t.Fatal(err)
	}
	removed, err := store.SweepOrphanTemp(time.Hour)
	if err != nil {
		t.Fatalf("清理临时文件失败: %v", err)
	}
	if removed != 1 {
		t.Fatalf("应清理 1 个滞留临时文件，实际 %d", removed)
	}
	if _, err := os.Stat(stale.TempPath); !os.IsNotExist(err) {
		t.Fatal("滞留临时文件应被删除")
	}
	if _, err := os.Stat(fresh.TempPath); err != nil {
		t.Fatal("新临时文件不应被误删")
	}

	keep := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 3}
	orphan := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 4}
	for _, dir := range []SubmissionDir{keep, orphan} {
		if _, err := store.PublishSubmissionFile(dir, saveTemp(t, store, "x"), "report.pdf"); err != nil {
			t.Fatalf("发布提交文件失败: %v", err)
		}
	}
	removed, err = store.SweepOrphanSubmissions(func(dir SubmissionDir) (bool, error) {
		return dir == keep, nil
	})
	if err != nil {
		t.Fatalf("清理孤立提交目录失败: %v", err)
	}
	if removed != 1 {
		t.Fatalf("应清理 1 个孤立提交目录，实际 %d", removed)
	}
	if _, err := os.Stat(filepath.Join(store.Root(), "submissions", "1", "2", "3")); err != nil {
		t.Fatal("有 DB 引用的提交目录不应被删除")
	}
	if _, err := os.Stat(filepath.Join(store.Root(), "submissions", "1", "2", "4")); !os.IsNotExist(err) {
		t.Fatal("无 DB 引用的提交目录应被删除")
	}
}

// publishCloneSource 在基准提交目录中发布一个源文件，返回相对路径与绝对路径。
func publishCloneSource(t *testing.T, store *Store, dir SubmissionDir, name, content string) (string, string) {
	t.Helper()
	rel, err := store.PublishSubmissionFile(dir, saveTemp(t, store, content), name)
	if err != nil {
		t.Fatalf("发布源文件失败: %v", err)
	}
	return rel, filepath.Join(store.Root(), rel)
}

// TestCloneSubmissionFileHardLinkAndIndependence 验证同文件系统创建硬链接、
// tar.gz 源码名保留以及清理新提交目录后源文件目录无损。
func TestCloneSubmissionFileHardLinkAndIndependence(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srcDir := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 3}
	dstDir := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 4}
	reportRel, reportAbs := publishCloneSource(t, store, srcDir, "report.pdf", "%PDF-1.4 report")
	codeRel, codeAbs := publishCloneSource(t, store, srcDir, "code.tar.gz", "gzip-code")
	watermarkRel, _ := publishCloneSource(t, store, srcDir, "watermark.txt", "wm-a\n")

	clonedReportRel, err := store.CloneSubmissionFile(dstDir, srcDir, reportRel, "report.pdf")
	if err != nil {
		t.Fatalf("克隆报告失败: %v", err)
	}
	if clonedReportRel != filepath.Join("submissions", "1", "2", "4", "report.pdf") {
		t.Fatalf("克隆路径不正确: %q", clonedReportRel)
	}
	srcInfo, err := os.Lstat(reportAbs)
	if err != nil {
		t.Fatal(err)
	}
	dstAbs := filepath.Join(store.Root(), clonedReportRel)
	dstInfo, err := os.Lstat(dstAbs)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(srcInfo, dstInfo) {
		t.Fatal("同文件系统克隆应创建硬链接")
	}

	// 源码克隆目标名使用源路径基名，保留 code.tar.gz。
	clonedCodeRel, err := store.CloneSubmissionFile(dstDir, srcDir, codeRel, filepath.Base(codeRel))
	if err != nil {
		t.Fatalf("克隆源码失败: %v", err)
	}
	if filepath.Base(clonedCodeRel) != "code.tar.gz" {
		t.Fatalf("克隆源码应保留 code.tar.gz，实际 %q", clonedCodeRel)
	}
	raw, err := os.ReadFile(filepath.Join(store.Root(), clonedCodeRel))
	if err != nil || string(raw) != "gzip-code" {
		t.Fatalf("克隆源码内容不正确: %v %q", err, string(raw))
	}
	if _, err := store.CloneSubmissionFile(dstDir, srcDir, watermarkRel, "watermark.txt"); err != nil {
		t.Fatalf("克隆水印失败: %v", err)
	}

	// 安全读取基准文件。
	rc, err := store.OpenSubmissionFile(srcDir, reportRel)
	if err != nil {
		t.Fatalf("打开基准文件失败: %v", err)
	}
	content, readErr := io.ReadAll(rc)
	rc.Close()
	if readErr != nil || string(content) != "%PDF-1.4 report" {
		t.Fatalf("读取基准文件内容不正确: %v %q", readErr, string(content))
	}

	// 清理新提交目录后源文件仍完好可读。
	if err := store.CleanupSubmission(dstDir); err != nil {
		t.Fatalf("清理新提交目录失败: %v", err)
	}
	if _, err := os.Lstat(dstAbs); !os.IsNotExist(err) {
		t.Fatalf("新提交目录应被删除: %v", err)
	}
	for _, item := range []struct {
		path string
		want string
	}{
		{reportAbs, "%PDF-1.4 report"},
		{codeAbs, "gzip-code"},
	} {
		raw, err := os.ReadFile(item.path)
		if err != nil || string(raw) != item.want {
			t.Fatalf("清理新目录后源文件应保持完好: %v %q", err, string(raw))
		}
	}
}

// TestCloneSubmissionFileFallbackCopyAndCleanup 强制触发跨设备回退复制分支，
// 并验证 copyFileAtomic 成功/失败路径及临时文件清理。
func TestCloneSubmissionFileFallbackCopyAndCleanup(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srcDir := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 3}
	dstDir := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 4}
	reportRel, reportAbs := publishCloneSource(t, store, srcDir, "report.pdf", "%PDF-1.4 fallback")

	// 移除 Store 的临时目录：回退复制必须在目标文件所在目录创建临时文件，绝不依赖 s.tmp。
	if err := os.RemoveAll(store.tmp); err != nil {
		t.Fatalf("移除 Store 临时目录失败: %v", err)
	}
	originalLink := linkFile
	linkFile = func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	}
	defer func() { linkFile = originalLink }()

	clonedRel, err := store.CloneSubmissionFile(dstDir, srcDir, reportRel, "report.pdf")
	if err != nil {
		t.Fatalf("跨设备回退复制应成功: %v", err)
	}
	linkFile = originalLink
	srcInfo, err := os.Lstat(reportAbs)
	if err != nil {
		t.Fatal(err)
	}
	dstAbs := filepath.Join(store.Root(), clonedRel)
	dstInfo, err := os.Lstat(dstAbs)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(srcInfo, dstInfo) {
		t.Fatal("回退复制不应与源文件共用 inode")
	}
	raw, err := os.ReadFile(dstAbs)
	if err != nil || string(raw) != "%PDF-1.4 fallback" {
		t.Fatalf("回退复制内容不正确: %v %q", err, string(raw))
	}
	if _, err := os.Stat(reportAbs); err != nil {
		t.Fatalf("回退复制后源文件应保持存在: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(dstAbs))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".clone-") {
			t.Fatalf("回退复制成功后不应残留临时文件: %s", entry.Name())
		}
	}

	// 直接执行 copyFileAtomic 成功路径：目标目录与源目录独立。
	work := t.TempDir()
	srcCopy := filepath.Join(work, "src.bin")
	if err := os.WriteFile(srcCopy, []byte("atomic-copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	dstDirPath := filepath.Join(work, "dst")
	if err := os.MkdirAll(dstDirPath, 0o750); err != nil {
		t.Fatal(err)
	}
	dstCopy := filepath.Join(dstDirPath, "copied.bin")
	if err := copyFileAtomic(srcCopy, dstCopy); err != nil {
		t.Fatalf("copyFileAtomic 应成功: %v", err)
	}
	copied, err := os.ReadFile(dstCopy)
	if err != nil || string(copied) != "atomic-copy" {
		t.Fatalf("copyFileAtomic 内容不正确: %v %q", err, string(copied))
	}

	// 拷贝中途失败（源为目录触发 EISDIR）：目标目录内不得残留临时文件或半成品。
	srcDirPath := filepath.Join(work, "not-a-file")
	if err := os.MkdirAll(srcDirPath, 0o750); err != nil {
		t.Fatal(err)
	}
	failDir := filepath.Join(work, "fail-copy")
	if err := os.MkdirAll(failDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := copyFileAtomic(srcDirPath, filepath.Join(failDir, "out.bin")); err == nil {
		t.Fatal("从目录复制应失败")
	}
	if entries, err := os.ReadDir(failDir); err != nil || len(entries) != 0 {
		t.Fatalf("拷贝失败后目标目录应无残留，实际 entries=%v err=%v", entries, err)
	}

	// 重命名阶段失败：目标已存在同名目录，临时文件仍必须清理且位于目标目录。
	renameDir := filepath.Join(work, "fail-rename")
	if err := os.MkdirAll(filepath.Join(renameDir, "out.bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := copyFileAtomic(srcCopy, filepath.Join(renameDir, "out.bin")); err == nil {
		t.Fatal("目标为目录时重命名应失败")
	}
	entries, err = os.ReadDir(renameDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "out.bin" {
		t.Fatalf("重命名失败后应只保留既有目标目录且无 .clone 临时文件，实际 %v", entries)
	}
	if matches, _ := filepath.Glob(filepath.Join(renameDir, ".clone-*")); len(matches) != 0 {
		t.Fatalf("重命名失败后不应残留临时文件: %v", matches)
	}
}

// TestCloneSubmissionFileRejectsUnsafe 验证目标已存在、源缺失、符号链接、
// 跨组/跨实验/路径穿越与非法文件名均被拒绝。
func TestCloneSubmissionFileRejectsUnsafe(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srcDir := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 3}
	dstDir := SubmissionDir{ExpID: 1, GroupID: 2, SubID: 4}
	reportRel, reportAbs := publishCloneSource(t, store, srcDir, "report.pdf", "%PDF-1.4 safe")

	// 合法克隆一次后目标已存在，禁止覆盖。
	if _, err := store.CloneSubmissionFile(dstDir, srcDir, reportRel, "report.pdf"); err != nil {
		t.Fatalf("首次克隆应成功: %v", err)
	}
	if _, err := store.CloneSubmissionFile(dstDir, srcDir, reportRel, "report.pdf"); err == nil ||
		!strings.Contains(err.Error(), "禁止覆盖") {
		t.Fatalf("目标已存在应拒绝覆盖，实际 %v", err)
	}

	// 源文件不存在。
	if _, err := store.CloneSubmissionFile(dstDir, srcDir,
		filepath.Join("submissions", "1", "2", "3", "missing.pdf"), "missing.pdf"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("源文件缺失应返回 ErrFileNotFound，实际 %v", err)
	}
	// 源为目录（非常规文件）。
	dirRel := filepath.Join("submissions", "1", "2", "3", "subdir")
	if err := os.MkdirAll(filepath.Join(store.Root(), dirRel), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CloneSubmissionFile(dstDir, srcDir, dirRel, "out.pdf"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("源为目录应返回 ErrFileNotFound，实际 %v", err)
	}
	// 源为符号链接：必须被 Lstat 拒绝。
	linkRel := filepath.Join("submissions", "1", "2", "3", "link.pdf")
	if err := os.Symlink(reportAbs, filepath.Join(store.Root(), linkRel)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CloneSubmissionFile(dstDir, srcDir, linkRel, "link-clone.pdf"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("符号链接源应返回 ErrUnsafePath，实际 %v", err)
	}
	if _, err := store.OpenSubmissionFile(srcDir, linkRel); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("OpenSubmissionFile 应拒绝符号链接，实际 %v", err)
	}

	// 跨组、跨实验、跨提交目录与路径穿越。
	if _, err := store.CloneSubmissionFile(dstDir, SubmissionDir{ExpID: 1, GroupID: 9, SubID: 3},
		reportRel, "report.pdf"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("跨组基准应返回 ErrUnsafePath，实际 %v", err)
	}
	if _, err := store.CloneSubmissionFile(dstDir, SubmissionDir{ExpID: 9, GroupID: 2, SubID: 3},
		reportRel, "report.pdf"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("跨实验基准应返回 ErrUnsafePath，实际 %v", err)
	}
	otherSubRel := filepath.Join("submissions", "1", "2", "9", "report.pdf")
	if _, err := store.CloneSubmissionFile(dstDir, srcDir, otherSubRel, "report.pdf"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("其他提交目录应返回 ErrUnsafePath，实际 %v", err)
	}
	traversal := filepath.Join("submissions", "1", "2", "3", "..", "..", "9", "3", "report.pdf")
	if _, err := store.CloneSubmissionFile(dstDir, srcDir, traversal, "report.pdf"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("路径穿越应返回 ErrUnsafePath，实际 %v", err)
	}
	if _, err := store.OpenSubmissionFile(srcDir, traversal); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("OpenSubmissionFile 应拒绝路径穿越，实际 %v", err)
	}

	// 非法目标名与目标目录 ID。
	for _, name := range []string{"", "a/b", "a\\b", ".", ".."} {
		if _, err := store.CloneSubmissionFile(dstDir, srcDir, reportRel, name); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("目标名 %q 应返回 ErrUnsafePath，实际 %v", name, err)
		}
	}
	if _, err := store.CloneSubmissionFile(SubmissionDir{}, srcDir, reportRel, "report.pdf"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("非法目标目录应返回 ErrUnsafePath，实际 %v", err)
	}
	if _, err := store.OpenSubmissionFile(SubmissionDir{}, reportRel); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("OpenSubmissionFile 非法目录应返回 ErrUnsafePath，实际 %v", err)
	}
}
