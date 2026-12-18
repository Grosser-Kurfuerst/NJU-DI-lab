// Package filestore 提供受控的本地文件暂存、原子发布与安全读取。
package filestore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 文件存储相关哨兵错误。
var (
	ErrTooLarge          = errors.New("文件超过大小上限")
	ErrUnsupportedFormat = errors.New("文件格式或魔数不合法")
	ErrUnsafePath        = errors.New("文件路径不安全")
	ErrFileNotFound      = errors.New("文件不存在")
)

// linkFile 为硬链接实现，测试可替换以确定性触发跨设备回退分支。
var linkFile = os.Link

// Store 管理 FILE_STORAGE_DIR 下的实验文件树。
type Store struct {
	root string
	tmp  string
}

// New 创建存储根目录与临时目录。
func New(root string) (*Store, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(abs, ".tmp")
	if err := os.MkdirAll(tmp, 0o750); err != nil {
		return nil, fmt.Errorf("创建文件存储目录失败: %w", err)
	}
	return &Store{root: abs, tmp: tmp}, nil
}

// Root 返回存储根目录。
func (s *Store) Root() string { return s.root }

// Saved 是写入临时目录后的文件信息。
type Saved struct {
	TempPath string
	SHA256   string
	Ext      string
	Size     int64
}

// SaveTemp 流式写入临时文件并校验大小与魔数，同时计算 SHA-256。
func (s *Store) SaveTemp(r io.Reader, maxBytes int64, ext string, magics [][]byte) (*Saved, error) {
	f, err := os.CreateTemp(s.tmp, "upload-*")
	if err != nil {
		return nil, err
	}
	tempPath := f.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tempPath)
		}
	}()

	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return nil, copyErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if n > maxBytes {
		return nil, ErrTooLarge
	}
	if len(magics) > 0 {
		head, err := readHead(tempPath, 512)
		if err != nil {
			return nil, err
		}
		matched := false
		for _, magic := range magics {
			if bytes.HasPrefix(head, magic) {
				matched = true
				break
			}
		}
		if !matched {
			return nil, ErrUnsupportedFormat
		}
	}
	keep = true
	return &Saved{
		TempPath: tempPath,
		SHA256:   hex.EncodeToString(h.Sum(nil)),
		Ext:      strings.ToLower(ext),
		Size:     n,
	}, nil
}

// Publish 将临时文件原子发布到 experiments/{id}/{sha256}{ext}；
// 相同内容已存在时保留原文件并删除临时文件。
func (s *Store) Publish(expID int64, saved *Saved) (string, error) {
	rel := filepath.Join("experiments", strconv.FormatInt(expID, 10), saved.SHA256+saved.Ext)
	abs, err := s.absPath(rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err == nil {
		_ = os.Remove(saved.TempPath)
		return rel, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.Rename(saved.TempPath, abs); err != nil {
		return "", err
	}
	return rel, nil
}

// RemoveTemp 清理临时文件（不存在时忽略）。
func (s *Store) RemoveTemp(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

// CleanupExperiment 删除某实验的整个文件目录。
func (s *Store) CleanupExperiment(expID int64) error {
	if expID <= 0 {
		return ErrUnsafePath
	}
	return os.RemoveAll(filepath.Join(s.root, "experiments", strconv.FormatInt(expID, 10)))
}

// Open 打开受控相对路径并返回文件与状态信息。
func (s *Store) Open(relPath string) (*os.File, os.FileInfo, error) {
	abs, err := s.absPath(relPath)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, ErrFileNotFound
		}
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, ErrFileNotFound
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	return f, info, nil
}

// OpenRead 按受控相对路径返回只读句柄，供评测期流式读取提交文件。
func (s *Store) OpenRead(relPath string) (io.ReadCloser, error) {
	abs, err := s.absPath(relPath)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrFileNotFound
		}
		return nil, err
	}
	return f, nil
}

// ContentDisposition 生成兼容中文文件名的 Content-Disposition 值。
func ContentDisposition(filename string, inline bool) string {
	kind := "attachment"
	if inline {
		kind = "inline"
	}
	return fmt.Sprintf("%s; filename*=UTF-8''%s", kind, encodeRFC5987(filename))
}

// encodeRFC5987 按 RFC 5987 attr-char 白名单做百分号编码。
func encodeRFC5987(value string) string {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		isAttr := strings.ContainsRune("!#$&+-.^_`|~", rune(c))
		if isAlphaNum || isAttr {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (s *Store) absPath(rel string) (string, error) {
	if rel == "" {
		return "", ErrFileNotFound
	}
	clean := filepath.Clean(rel)
	sep := string(os.PathSeparator)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+sep) {
		return "", ErrUnsafePath
	}
	abs := filepath.Join(s.root, clean)
	inside, err := filepath.Rel(s.root, abs)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+sep) {
		return "", ErrUnsafePath
	}
	return abs, nil
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	read, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:read], nil
}

// SubmissionDir 是一次提交的存储目录标识。
type SubmissionDir struct {
	ExpID   int64
	GroupID int64
	SubID   int64
}

// PublishSubmissionFile 把临时文件原子移入 submissions/{exp}/{group}/{sub}/{name}。
// 提交目录按自增 sub_id 独立，永不复用或覆盖既有提交目录。
func (s *Store) PublishSubmissionFile(dir SubmissionDir, saved *Saved, name string) (string, error) {
	if dir.ExpID <= 0 || dir.GroupID <= 0 || dir.SubID <= 0 || name == "" {
		return "", ErrUnsafePath
	}
	rel := filepath.Join("submissions", strconv.FormatInt(dir.ExpID, 10),
		strconv.FormatInt(dir.GroupID, 10), strconv.FormatInt(dir.SubID, 10), name)
	abs, err := s.absPath(rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err == nil {
		return "", fmt.Errorf("提交文件已存在，禁止覆盖: %s", rel)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.Rename(saved.TempPath, abs); err != nil {
		return "", err
	}
	return rel, nil
}

// validateSubmissionFile 校验基准提交目录内的文件路径与文件类型。
// 必须使用 os.Lstat，拒绝符号链接、非常规文件、缺失文件与越出目标提交目录的路径。
func (s *Store) validateSubmissionFile(dir SubmissionDir, relPath string) (string, error) {
	if dir.ExpID <= 0 || dir.GroupID <= 0 || dir.SubID <= 0 {
		return "", ErrUnsafePath
	}
	prefix := filepath.Join("submissions", strconv.FormatInt(dir.ExpID, 10),
		strconv.FormatInt(dir.GroupID, 10), strconv.FormatInt(dir.SubID, 10)) + string(os.PathSeparator)
	clean := filepath.Clean(relPath)
	if !strings.HasPrefix(clean, prefix) {
		return "", ErrUnsafePath
	}
	abs, err := s.absPath(clean)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", ErrFileNotFound
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", ErrUnsafePath
	}
	if !info.Mode().IsRegular() {
		return "", ErrFileNotFound
	}
	return abs, nil
}

// OpenSubmissionFile 安全读取基准提交目录内的文件，供事务外预解析沿用 CSV 使用。
func (s *Store) OpenSubmissionFile(dir SubmissionDir, relPath string) (io.ReadCloser, error) {
	abs, err := s.validateSubmissionFile(dir, relPath)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrFileNotFound
		}
		return nil, err
	}
	return f, nil
}

// CloneSubmissionFile 在目标提交目录下复用基准提交文件：优先硬链接，
// 跨设备/权限/链接数上限等场景回退为同目录原子复制，旧文件保持不变。
func (s *Store) CloneSubmissionFile(dstDir, srcDir SubmissionDir, srcRelPath, name string) (string, error) {
	if dstDir.ExpID <= 0 || dstDir.GroupID <= 0 || dstDir.SubID <= 0 ||
		name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return "", ErrUnsafePath
	}
	srcAbs, err := s.validateSubmissionFile(srcDir, srcRelPath)
	if err != nil {
		return "", err
	}
	rel := filepath.Join("submissions", strconv.FormatInt(dstDir.ExpID, 10),
		strconv.FormatInt(dstDir.GroupID, 10), strconv.FormatInt(dstDir.SubID, 10), name)
	dstAbs, err := s.absPath(rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dstAbs), 0o750); err != nil {
		return "", err
	}
	if _, err := os.Lstat(dstAbs); err == nil {
		return "", fmt.Errorf("提交文件已存在，禁止覆盖: %s", rel)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := linkFile(srcAbs, dstAbs); err != nil {
		if errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.EPERM) ||
			errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EMLINK) {
			if copyErr := copyFileAtomic(srcAbs, dstAbs); copyErr != nil {
				return "", copyErr
			}
		} else {
			return "", err
		}
	}
	return rel, nil
}

// copyFileAtomic 在目标文件所在目录创建临时文件并原子重命名，失败时清理临时文件。
func copyFileAtomic(srcAbs, dstAbs string) error {
	src, err := os.Open(srcAbs)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dstAbs), ".clone-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dstAbs); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// CleanupSubmission 删除某次提交的整个存储目录。
func (s *Store) CleanupSubmission(dir SubmissionDir) error {
	if dir.ExpID <= 0 || dir.GroupID <= 0 || dir.SubID <= 0 {
		return ErrUnsafePath
	}
	return os.RemoveAll(filepath.Join(s.root, "submissions", strconv.FormatInt(dir.ExpID, 10),
		strconv.FormatInt(dir.GroupID, 10), strconv.FormatInt(dir.SubID, 10)))
}

// SweepOrphanTemp 清理临时目录中滞留超过 maxAge 的残留上传文件。
func (s *Store) SweepOrphanTemp(maxAge time.Duration) (int, error) {
	entries, err := os.ReadDir(s.tmp)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	deadline := time.Now().Add(-maxAge)
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(deadline) {
			continue
		}
		if err := os.Remove(filepath.Join(s.tmp, entry.Name())); err == nil {
			removed++
		}
	}
	return removed, nil
}

// SweepOrphanSubmissions 删除 isReferenced 判定为无 DB 引用的孤立提交目录。
func (s *Store) SweepOrphanSubmissions(isReferenced func(dir SubmissionDir) (bool, error)) (int, error) {
	root := filepath.Join(s.root, "submissions")
	experiments, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, expEntry := range experiments {
		if !expEntry.IsDir() {
			continue
		}
		expID, err := strconv.ParseInt(expEntry.Name(), 10, 64)
		if err != nil {
			continue
		}
		groups, err := os.ReadDir(filepath.Join(root, expEntry.Name()))
		if err != nil {
			continue
		}
		for _, groupEntry := range groups {
			if !groupEntry.IsDir() {
				continue
			}
			groupID, err := strconv.ParseInt(groupEntry.Name(), 10, 64)
			if err != nil {
				continue
			}
			subs, err := os.ReadDir(filepath.Join(root, expEntry.Name(), groupEntry.Name()))
			if err != nil {
				continue
			}
			for _, subEntry := range subs {
				if !subEntry.IsDir() {
					continue
				}
				subID, err := strconv.ParseInt(subEntry.Name(), 10, 64)
				if err != nil {
					continue
				}
				dir := SubmissionDir{ExpID: expID, GroupID: groupID, SubID: subID}
				referenced, err := isReferenced(dir)
				if err != nil {
					return removed, err
				}
				if referenced {
					continue
				}
				if err := s.CleanupSubmission(dir); err == nil {
					removed++
				}
			}
		}
	}
	return removed, nil
}
