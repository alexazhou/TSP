package unit_test

import (
	"os"
	"testing"
)

// chdirTemp 切到 dir 并在当前测试结束时还原工作目录。
//
// 用 os.Chdir + t.Cleanup 而不是 testing.T.Chdir：后者是 Go 1.24 才新增的方法，
// 而本仓 go.mod 基线是 `go 1.20`、CI（.github/workflows/test-gtsp.yml /
// release.yml）把工具链钉在 `go-version: '1.23'`（实测 1.23.12），
// 直接用 t.Chdir 会让 test/unit 在 CI 上 **编译失败**（`t.Chdir undefined`），
// 进而使 tag 触发的 release 门控失败、发不出产物。
//
// 语义与 t.Chdir 等价的部分：进入目录、测试结束（含 t.Fatal/panic）后还原；
// 不等价的部分：不阻止 t.Parallel（本包这些子测试都是串行的，切目录本身就不兼容并行）。
func chdirTemp(t *testing.T, dir string) {
	t.Helper()

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd before chdir: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prev); err != nil {
			t.Errorf("restore working directory to %s: %v", prev, err)
		}
	})
}
