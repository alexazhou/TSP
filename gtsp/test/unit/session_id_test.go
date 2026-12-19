package unit_test

import (
	"regexp"
	"sync"
	"testing"

	"gTSP/src/api"
)

// 会话 ID 是 YYYYMMDD-HHMMSS.mmm 形状，但 Go 的 ".999" 会去掉小数末尾的 0
// （毫秒为 0 时连小数点都不输出），所以小数部分可有可无。
var sessionIDPattern = regexp.MustCompile(`^\d{8}-\d{6}(\.\d{1,3})?$`)

// TestGenerateSessionIDUniqueInBurst 钉住 #669 的根因：
// 旧实现只取 time.Now() 的毫秒时间戳，同一毫秒内创建的两个会话拿到同一个 ID。
// 会话 ID 不只是个标签——它是每个会话的日志文件名，也是
// GlobalProcessRegistry.KillSession 划定「断开时该杀谁」的 key；撞 ID 会让两个
// 会话共写一份日志，且先断开的那个会话把另一个会话的后台进程一起杀掉
// （CI run 50528444033 的 TestMultiSession_WebSocketAndLogging/M1_M3）。
// 连发 200 个 ID 在旧实现下几乎必然出现重复（200 次调用远不到 1ms），
// 修复后必须全部唯一、且符合既有格式。
func TestGenerateSessionIDUniqueInBurst(t *testing.T) {
	const n = 200
	seen := make(map[string]int, n)
	for i := 0; i < n; i++ {
		id := api.GenerateSessionID()
		if !sessionIDPattern.MatchString(id) {
			t.Fatalf("session ID %q does not match expected timestamp format", id)
		}
		if first, dup := seen[id]; dup {
			t.Fatalf("duplicate session ID %q: first issued at call %d, again at call %d", id, first, i)
		}
		seen[id] = i
	}
}

// TestGenerateSessionIDUniqueConcurrent 覆盖并发建会话（并行的 WebSocket
// 连接）：多个 goroutine 同时调用也必须拿到互不相同的 ID。
// 只把时间戳读改写做成非原子步骤就会在这里撞 ID。
func TestGenerateSessionIDUniqueConcurrent(t *testing.T) {
	const workers, perWorker = 8, 50
	var mu sync.Mutex
	seen := make(map[string]int, workers*perWorker)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := api.GenerateSessionID()
				mu.Lock()
				seen[id]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(seen) != workers*perWorker {
		dups := 0
		for _, c := range seen {
			if c > 1 {
				dups++
			}
		}
		t.Fatalf("session IDs are not unique under concurrency: got %d distinct of %d issued (%d duplicate IDs)",
			len(seen), workers*perWorker, dups)
	}
}
