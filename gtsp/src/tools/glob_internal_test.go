package tools

// glob 的「`.git` 目录及子目录不作搜索起点」判据（globSearchDirInSkippedDir）。
// 关键点：按工作区根的相对路径判断；**无法求相对路径**（Windows 跨盘符 / 沙箱外）
// 时不能只看最后一段目录名 —— 那会漏掉 `.git` 的子目录（如 `.git/objects`），
// 实测 Windows CI 上「搜索起点是 .git 或其子目录」这条就因此变红。

import (
	"path/filepath"
	"testing"

	"gTSP/src/api"
)

func TestGlobSearchDirInSkippedDirDetectsGitSubdirs(t *testing.T) {
	root := t.TempDir()
	oldRoot := api.GetWorkdirRoot()
	if err := api.SetWorkdirRoot(root); err != nil {
		t.Fatalf("SetWorkdirRoot: %v", err)
	}
	t.Cleanup(func() { _ = api.SetWorkdirRoot(oldRoot) })

	// 工作区内：相对路径命中任一段 `.git` 即跳过。
	for _, rel := range []string{
		".git",
		filepath.Join(".git", "objects"),
		filepath.Join("sub", ".git", "config"),
	} {
		if !globSearchDirInSkippedDir(filepath.Join(root, rel)) {
			t.Errorf("expected skipped for %q", rel)
		}
	}
	if globSearchDirInSkippedDir(filepath.Join(root, "src")) {
		t.Errorf("expected not skipped for src")
	}

	// 无法求相对路径（沙箱外 / Windows 跨盘符）：按绝对路径的目录段判断，
	// `.git` 的子目录也必须判为跳过。
	outside := filepath.Join(filepath.Dir(root), "outside", ".git", "objects")
	if !globSearchDirInSkippedDir(outside) {
		t.Errorf("expected skipped for outside .git subdir: %q", outside)
	}
	if globSearchDirInSkippedDir(filepath.Join(filepath.Dir(root), "outside", "src")) {
		t.Errorf("expected not skipped for outside src")
	}
}
