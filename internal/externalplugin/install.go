package externalplugin

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var (
	// ErrInvalidPluginBundle 表示上传的插件包格式或清单无效。
	ErrInvalidPluginBundle = errors.New("invalid plugin bundle")
	// ErrPluginBundleTooLarge 表示插件包超出允许大小限制。
	ErrPluginBundleTooLarge = errors.New("plugin bundle exceeds maximum allowed size")
	// ErrPluginNotFound 表示指定的外部插件清单不存在。
	ErrPluginNotFound = errors.New("external plugin not found")
	// ErrBuiltinPluginConflict 表示外部插件尝试覆盖内置插件类型。
	ErrBuiltinPluginConflict = errors.New("plugin type conflicts with built-in extension")

	manifestNameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+\.json$`)
)

const (
	maxPluginEntries      = 32
	maxPluginUncompressed = int64(128 << 20) // 128 MiB
)

// InstallBundle 校验并安装 .tar.gz / .tgz / .zip 外部插件包到插件目录，随后触发热重载。
// 安装过程会拒绝路径穿越、符号链接/硬链接、超限解压、缺失可执行文件以及覆盖内置插件类型。
func (m *Manager) InstallBundle(r io.Reader, filename string, maxBytes int64) (PluginInfo, ChangeSet, error) {
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	lower := strings.ToLower(strings.TrimSpace(filename))
	isTarGz := strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
	isZip := strings.HasSuffix(lower, ".zip")
	if !isTarGz && !isZip {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: only .tar.gz, .tgz, or .zip archives are supported", ErrInvalidPluginBundle)
	}

	stageDir, err := os.MkdirTemp("", "jetlinks-plugin-stage-*")
	if err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	archivePath := filepath.Join(stageDir, "bundle.archive")
	af, err := os.Create(archivePath)
	if err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}
	written, err := io.Copy(af, io.LimitReader(r, maxBytes+1))
	closeErr := af.Close()
	if err != nil {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: read archive: %v", ErrInvalidPluginBundle, err)
	}
	if closeErr != nil {
		return PluginInfo{}, ChangeSet{}, closeErr
	}
	if written > maxBytes {
		return PluginInfo{}, ChangeSet{}, ErrPluginBundleTooLarge
	}

	rawExtractDir := filepath.Join(stageDir, "extract")
	if err := os.MkdirAll(rawExtractDir, 0o750); err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}
	var extractedFiles []string
	if isTarGz {
		extractedFiles, err = extractPluginTarGz(archivePath, rawExtractDir)
	} else {
		extractedFiles, err = extractPluginZip(archivePath, rawExtractDir)
	}
	if err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}
	if len(extractedFiles) == 0 {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: archive is empty", ErrInvalidPluginBundle)
	}

	// 支持扁平归档与单层顶层目录归档。
	extractRoot := rawExtractDir
	relFiles := extractedFiles
	if prefix, ok := singleCommonTopDir(extractedFiles); ok {
		extractRoot = filepath.Join(rawExtractDir, prefix)
		trimmed := make([]string, 0, len(extractedFiles))
		for _, f := range extractedFiles {
			trimmed = append(trimmed, strings.TrimPrefix(f, prefix+"/"))
		}
		relFiles = trimmed
	}

	// 在暂存根目录寻找唯一的 *.json 清单文件。
	var rootManifests []string
	for _, f := range relFiles {
		if !strings.Contains(f, "/") && manifestNameRe.MatchString(f) {
			rootManifests = append(rootManifests, f)
		}
	}
	if len(rootManifests) != 1 {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: archive must contain exactly one top-level *.json manifest (found %d)", ErrInvalidPluginBundle, len(rootManifests))
	}
	manifestName := rootManifests[0]
	stageManifestPath := filepath.Join(extractRoot, manifestName)

	// 先解析清单获取 command 并在非 Windows 上赋予可执行权限后再做 loadManifest 校验。
	rawManifest, err := os.ReadFile(stageManifestPath)
	if err != nil {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: read manifest: %v", ErrInvalidPluginBundle, err)
	}
	var parsed Manifest
	if err := json.Unmarshal(rawManifest, &parsed); err != nil {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: decode manifest: %v", ErrInvalidPluginBundle, err)
	}
	if parsed.Command == "" {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: manifest command is required", ErrInvalidPluginBundle)
	}
	stageCmdPath := parsed.Command
	if !filepath.IsAbs(stageCmdPath) {
		stageCmdPath = filepath.Join(extractRoot, stageCmdPath)
	}
	if absCmd, err := filepath.Abs(stageCmdPath); err == nil {
		if absRoot, err := filepath.Abs(extractRoot); err == nil {
			if rel, err := filepath.Rel(absRoot, absCmd); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if runtime.GOOS != "windows" {
					_ = os.Chmod(absCmd, 0o755)
				}
			}
		}
	}

	manifest, err := loadManifest(extractRoot, stageManifestPath)
	if err != nil {
		return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: %v", ErrInvalidPluginBundle, err)
	}

	// 检查是否与内置插件类型冲突（允许覆盖已安装的同名外部插件）。
	if err := m.checkBuiltinConflict(manifest); err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}

	if err := os.MkdirAll(m.directory, 0o750); err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}
	absDir, err := filepath.Abs(m.directory)
	if err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}

	// 先写入非清单文件（二进制及资源），最后原子写入 manifest，防止 watch 看到半安装状态。
	relCmd, _ := filepath.Rel(extractRoot, manifest.commandPath)
	for _, rf := range relFiles {
		if rf == manifestName {
			continue
		}
		src := filepath.Join(extractRoot, filepath.FromSlash(rf))
		dst := filepath.Join(absDir, filepath.FromSlash(rf))
		if err := ensureInsideDir(absDir, dst); err != nil {
			return PluginInfo{}, ChangeSet{}, fmt.Errorf("%w: unsafe destination %s", ErrInvalidPluginBundle, rf)
		}
		mode := os.FileMode(0o644)
		if filepath.Clean(filepath.FromSlash(rf)) == filepath.Clean(relCmd) && runtime.GOOS != "windows" {
			mode = 0o755
		}
		if err := copyFileAtomic(src, dst, mode); err != nil {
			return PluginInfo{}, ChangeSet{}, err
		}
	}
	finalManifest := filepath.Join(absDir, manifestName)
	if err := copyFileAtomic(stageManifestPath, finalManifest, 0o644); err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}

	cs, err := m.Reload()
	if err != nil {
		return PluginInfo{}, ChangeSet{}, err
	}
	for _, info := range m.List() {
		if info.Manifest == manifestName {
			return info, cs, nil
		}
	}
	return PluginInfo{
		Kind:       manifest.Kind,
		Manifest:   manifestName,
		Command:    manifest.Command,
		Descriptor: manifest.Descriptor,
	}, cs, nil
}

// RemovePlugin 卸载并删除指定的外部插件清单及其未被引用的可执行文件，随后触发热重载。
func (m *Manager) RemovePlugin(manifestName string) (ChangeSet, error) {
	cleanName := strings.TrimSpace(manifestName)
	if !manifestNameRe.MatchString(cleanName) || strings.ContainsAny(cleanName, `/\`) || strings.Contains(cleanName, "..") {
		return ChangeSet{}, fmt.Errorf("%w: invalid manifest name %q", ErrInvalidPluginBundle, manifestName)
	}
	absDir, err := filepath.Abs(m.directory)
	if err != nil {
		return ChangeSet{}, err
	}
	manifestPath := filepath.Join(absDir, cleanName)
	if err := ensureInsideDir(absDir, manifestPath); err != nil {
		return ChangeSet{}, fmt.Errorf("%w: unsafe manifest path", ErrInvalidPluginBundle)
	}
	if _, err := os.Stat(manifestPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ChangeSet{}, ErrPluginNotFound
		}
		return ChangeSet{}, err
	}

	// 记录对应可执行文件路径，在删除清单后若无人引用则一并清理。
	cmdPath := ""
	cleanManifestPath := filepath.Clean(manifestPath)
	m.mu.RLock()
	for _, existing := range m.plugins {
		if filepath.Clean(existing.manifestPath) == cleanManifestPath || filepath.Base(existing.manifestPath) == cleanName {
			cmdPath = existing.commandPath
			break
		}
	}
	m.mu.RUnlock()
	if cmdPath == "" {
		if loaded, err := loadManifest(absDir, manifestPath); err == nil {
			cmdPath = loaded.commandPath
		}
	}

	if err := os.Remove(manifestPath); err != nil {
		return ChangeSet{}, err
	}

	if cmdPath != "" {
		if absCmd, err := filepath.Abs(cmdPath); err == nil {
			if ensureInsideDir(absDir, absCmd) == nil && !m.isCommandReferenced(cleanManifestPath, absCmd) {
				_ = os.Remove(absCmd)
			}
		}
	}

	return m.Reload()
}

func (m *Manager) isCommandReferenced(excludeManifestPath, targetCmd string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, mf := range m.plugins {
		if filepath.Clean(mf.manifestPath) == excludeManifestPath {
			continue
		}
		if abs, err := filepath.Abs(mf.commandPath); err == nil && abs == targetCmd {
			return true
		}
	}
	return false
}

func (m *Manager) checkBuiltinConflict(manifest Manifest) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ownedByExternal := func(kind, typ string) bool {
		for _, existing := range m.plugins {
			if existing.Kind == kind && existing.Descriptor.Type == typ {
				return true
			}
		}
		return false
	}
	switch manifest.Kind {
	case KindDriver:
		if m.drivers != nil && m.drivers.Has(manifest.Descriptor.Type) && !ownedByExternal(KindDriver, manifest.Descriptor.Type) {
			return fmt.Errorf("%w: driver %q is built-in", ErrBuiltinPluginConflict, manifest.Descriptor.Type)
		}
	case KindNorth:
		if m.north != nil {
			if _, exists := m.north.Descriptor(manifest.Descriptor.Type); exists && !ownedByExternal(KindNorth, manifest.Descriptor.Type) {
				return fmt.Errorf("%w: north app %q is built-in", ErrBuiltinPluginConflict, manifest.Descriptor.Type)
			}
		}
	}
	return nil
}

func extractPluginTarGz(archivePath, destDir string) ([]string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%w: open gzip: %v", ErrInvalidPluginBundle, err)
	}
	defer func() { _ = gzr.Close() }()

	tr := tar.NewReader(gzr)
	var files []string
	var totalBytes int64
	entries := 0

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: read tar: %v", ErrInvalidPluginBundle, err)
		}
		entries++
		if entries > maxPluginEntries {
			return nil, fmt.Errorf("%w: too many entries in archive (max %d)", ErrInvalidPluginBundle, maxPluginEntries)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg, tar.TypeRegA:
		default:
			return nil, fmt.Errorf("%w: unsupported archive entry type for %q", ErrInvalidPluginBundle, hdr.Name)
		}

		cleanRel, err := sanitizeArchiveEntryPath(hdr.Name)
		if err != nil {
			return nil, err
		}
		target := filepath.Join(destDir, filepath.FromSlash(cleanRel))
		if err := ensureInsideDir(destDir, target); err != nil {
			return nil, fmt.Errorf("%w: unsafe entry path %q", ErrInvalidPluginBundle, hdr.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return nil, err
		}
		n, err := writeLimitedFile(target, tr, maxPluginUncompressed-totalBytes, os.FileMode(hdr.Mode)&0o755)
		if err != nil {
			return nil, err
		}
		totalBytes += n
		files = append(files, cleanRel)
	}
	return files, nil
}

func extractPluginZip(archivePath, destDir string) ([]string, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, fmt.Errorf("%w: open zip: %v", ErrInvalidPluginBundle, err)
	}
	defer func() { _ = zr.Close() }()

	if len(zr.File) > maxPluginEntries {
		return nil, fmt.Errorf("%w: too many entries in archive (max %d)", ErrInvalidPluginBundle, maxPluginEntries)
	}
	var files []string
	var totalBytes int64
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		if zf.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: symlinks are not allowed in plugin bundle (%q)", ErrInvalidPluginBundle, zf.Name)
		}
		cleanRel, err := sanitizeArchiveEntryPath(zf.Name)
		if err != nil {
			return nil, err
		}
		target := filepath.Join(destDir, filepath.FromSlash(cleanRel))
		if err := ensureInsideDir(destDir, target); err != nil {
			return nil, fmt.Errorf("%w: unsafe entry path %q", ErrInvalidPluginBundle, zf.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return nil, err
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, err
		}
		n, wErr := writeLimitedFile(target, rc, maxPluginUncompressed-totalBytes, zf.Mode()&0o755)
		_ = rc.Close()
		if wErr != nil {
			return nil, wErr
		}
		totalBytes += n
		files = append(files, cleanRel)
	}
	return files, nil
}

func sanitizeArchiveEntryPath(raw string) (string, error) {
	normalized := strings.ReplaceAll(raw, `\`, "/")
	normalized = strings.TrimPrefix(normalized, "./")
	if normalized == "" || strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("%w: absolute or empty archive path %q", ErrInvalidPluginBundle, raw)
	}
	cleaned := path.Clean(normalized)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("%w: path traversal in archive entry %q", ErrInvalidPluginBundle, raw)
	}
	return cleaned, nil
}

func singleCommonTopDir(files []string) (string, bool) {
	var top string
	for _, f := range files {
		idx := strings.IndexByte(f, '/')
		if idx <= 0 {
			return "", false
		}
		dir := f[:idx]
		if top == "" {
			top = dir
		} else if top != dir {
			return "", false
		}
	}
	if top == "" {
		return "", false
	}
	return top, true
}

func ensureInsideDir(root, target string) error {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("path escapes root directory")
	}
	return nil
}

func writeLimitedFile(target string, r io.Reader, remaining int64, mode os.FileMode) (int64, error) {
	if remaining < 0 {
		return 0, ErrPluginBundleTooLarge
	}
	if mode == 0 {
		mode = 0o644
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(r, remaining+1))
	closeErr := out.Close()
	if err != nil {
		_ = os.Remove(target)
		return 0, err
	}
	if closeErr != nil {
		_ = os.Remove(target)
		return 0, closeErr
	}
	if n > remaining {
		_ = os.Remove(target)
		return 0, ErrPluginBundleTooLarge
	}
	return n, nil
}

func copyFileAtomic(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".install-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, mode)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
