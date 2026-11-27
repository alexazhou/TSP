# gtsp 进程输出缓存与截断简化重构方案（v2 · 四层正交架构）

> **状态**：架构组评审定稿（待实施）
> **基线**：基于 Phase 1（`5e46f2b` + `b4b4b49` + `22231ff`）复盘重构
> **涉及模块**：
> - 新增 `gtsp/src/api/ring_buffer.go`（Layer 1：一维逻辑数组环形容器 `RingBuffer`）
> - 新增 `gtsp/src/api/cr_line_writer.go`（Layer 2：终端 `\r` 行覆盖状态机 `CRLineWriter`）
> - 改造 `gtsp/src/api/process.go`（Layer 3：进程流协调器 `ProcBuffer` = `Mutex` + `headBuf` + `RingBuffer` + `CRLineWriter`）
> - 新增 `gtsp/src/tools/output_render.go`（Layer 4：纯输出裁剪、UTF-8 边界对齐与 Marker 渲染器）
> - 改造 `gtsp/src/tools/execute_bash.go`、`gtsp/src/tools/process_output.go`
> - 同步 `spec/tools/execute_bash.md`、`spec/tools/process_output.md` 及单测/E2E 测试

---

## 1. 复盘与核心问题

Phase 1（单一 512 KB 环形缓冲 + 4 种读取模式 + 缓冲层 UTF-8 双向对齐）解决了“写满丢新数据”和“轮询重拉全量”的问题，但在实际审视与使用中暴露出 5 个明显设计缺陷：

1. **职责未分层，状态高度耦合**：`process.go` 将环形物理内存管理、UTF-8 字符边界扫描、快照读取与进程生命周期管理揉在同一个文件；`execute_bash.go` 将进程树启动/超时状态机与 280 行的文本裁剪/Marker 渲染揉在同一个文件（`process_output.go` 跨文件调用 `execute_bash.go` 的私有渲染函数）。
2. **伪 Head 误导 Agent**：单环覆写（`overflow == true`）后，`ReadHeadTail` 返回的所谓 `Head` 其实是“倒数 512 KB 处随机截出的腰部残片”，并非命令真正的开头；且 `earlier output evicted by buffer` marker 位置与语义失真，白白浪费 20% 预算。
3. **默认单次输出偏大，浪费上下文**：当前单流上限 50 KB / 1000 行，双流（`stdout` + `stderr`）合计最高 100 KB（约 2.5–3.5 万 tokens）。大多数构建/测试命令只需要少量开头上下文和最后几百行结果。
4. **缓冲层 UTF-8 对齐过于复杂且易出边界 bug**：为了在 buffer 层强行对齐 UTF-8，引入了 `alignCeilLocked`（起点跳过）、`trimPartialRuneSuffix`（终点回退）、`ReadFrom` 向前扩读 `UTFMax-1` 字节、`SkippedBytes` 以及“页大小偏差 ≤ 3 B”契约，直接引发了两次返工补丁（`b4b4b49`、`22231ff`）和大量边界判断。
5. **未处理裸 `\r` 进度条覆盖**：`curl`、`pip`、`cargo`、`docker`、`tqdm` 等工具使用裸 `\r` 原地刷新进度条，未折叠时会迅速冲爆 512 KB 环缓冲（挤掉前面真正有用的日志）并占满返回给 Agent 的输出预算。

---

## 2. 第一性原理与四层正交架构

从第一性原理审视，进程输出从管道字节流到最终呈现给 Agent，本质上是由下至上**四个完全正交的单一职责层**。将底层数据结构与状态机剥离为独立类后，各层互不泄漏内部细节：

```
  进程管道字节流 (stdout / stderr)
        │
        ▼
┌─────────────────────────────────────────────────────────────────┐
│ Layer 3: ProcBuffer (并发协调 Mutex + [0, 4KB) 写透分片 headBuf) │
│   │                                                             │
│   ├─► Layer 2: CRLineWriter (终端 \r/\n 行内光标状态机)         │
│   │       仅维护 lineStart / cursor 两个一维逻辑下标 int64       │
│   │                                                             │
│   └─► Layer 1: RingBuffer   (一维逻辑字节数组 A[0 .. Len()))    │
│           对外提供 WriteAt / Slice / Start / Len，隐藏环形回绕   │
└─────────────────────────────────────────────────────────────────┘
        │ 纯 bytes 快照 (HeadTailSnapshot / TailSnapshot / ReadSliceResult)
        ▼
┌─────────────────────────────────────────────────────────────────┐
│ Layer 4: OutputRenderer (20KB/300行裁剪 + 切点 UTF-8 + Marker)   │
└─────────────────────────────────────────────────────────────────┘
```

### 四条核心设计原则

1. **Layer 1 (`RingBuffer`) 抽象为一维逻辑数组 `A[0 .. Len())`**：
   - 对外只提供一维下标读写接口 `WriteAt(offset, p)` 与 `Slice(from, to)`，以及有效窗口边界 `Start()` 与总长度 `Len()`。
   - **完全隐藏物理容量 `maxBytes`、物理起点 `head`、取模回绕时机与受控扩容**，上层无需感知何时跨越 `ringMax`。
2. **Layer 2 (`CRLineWriter`) 仅用两个一维绝对下标处理 `\r` 覆盖**：
   - 只维护 `lineStart int64`（当前未换行行起点，即已定稿字节数 `CommittedBytes`）与 `cursor int64`（当前写光标）两个一维坐标。
   - 普通字节直接调用一句 `sink.WriteAt(cursor, seg)`（由 `WriteAt` 内部统一完成环内原地覆写与末尾追加）；遇 `\r` 令 `cursor = max(lineStart, sink.Start())`；遇 `\n` 在末尾追加 `'\n'` 并推进 `lineStart = sink.Len()`；`Flush()` 仅需幂等赋值 `lineStart = sink.Len()`。
   - **零 `pendingCR` 状态、零相对长度换算、零满环计数特判**。
3. **Layer 3 (`ProcBuffer`) 将 `headBuf` 作为一维数组 `[0, 4 KB)` 的写透镜像**：
   - `headBuf`（4 KB）固定映射一维数组的 `[0, 4 KB)` 头部区间，`RingBuffer`（512 KB）映射 `[Start(), Len())` 尾部滑动区间。
   - 写入 `writeAtLocked(offset, p)` 时：只要 `offset < 4 KB`，就同步将落在 `[0, 4 KB)` 内的字节写透到 `headBuf`，同时调 `ring.WriteAt(offset, p)`。
   - **结构性定稿保证**：在 `lineStart < 4 KB` 期间，前 4 KB 内的 `\r` 进度条覆写会实时反映到 `headBuf`；**一旦 `lineStart >= 4 KB`，由于 `cursor = max(lineStart, Start()) >= 4 KB`，后续任何写入都绝不可能再触碰 `[0, 4 KB)`，`headBuf` 自然永久定稿**。无需任何“跨越 `ringMax` 前冻结”的回调钩子，读取 `Head` 也无需区分是否溢出。
4. **Layer 4 (`OutputRenderer`) 纯渲染 + 默认预算收紧至 20 KB / 300 行**：
   - 缓冲层（Layer 1~3）**纯 bytes、零 `unicode/utf8` 依赖**。
   - `OutputRenderer`（独立文件 `gtsp/src/tools/output_render.go`）统一负责按 `\n` 切行、切点处 `utf8Floor`/`utf8Ceil`、区间防重叠计算与 Marker 拼接；单流默认上限从 **50 KB / 1000 行** 收紧至 **20 KB / 300 行**（`Head+Tail` = 4 KB 真头 + 16 KB 尾，若头未用满则剩余预算自动让给尾）。

---

## 3. 分层详细设计

### 3.1 Layer 1：`RingBuffer`（`gtsp/src/api/ring_buffer.go`）

#### 结构与接口

`RingBuffer` 是一个无锁、纯字节的一维滑动窗口数组 `A[0 .. Len())`，只保留最后 `maxBytes` 个字节 `[Start(), Len())`：

```go
type RingBuffer struct {
    maxBytes int    // 物理窗口容量上限（默认 512 KB）
    buf      []byte // 物理环形存储（受控扩容：cap(buf) <= maxBytes 恒成立）
    head     int    // 最老保留字节的物理下标（未满环时恒为 0）
    length   int64  // 一维数组的逻辑总长度 Len()
}

func NewRingBuffer(maxBytes int) RingBuffer

// WriteAt 在一维数组逻辑下标 offset 处写入 p。
// 前置契约：0 <= offset <= r.Len()（若 offset < 0 或 offset > r.Len() 直接 panic，防止产生未定义空洞）。
func (r *RingBuffer) WriteAt(offset int64, p []byte)

// Append 在一维数组末尾追加 p，等价于 r.WriteAt(r.Len(), p)。
func (r *RingBuffer) Append(p []byte)

// Slice 读取一维数组 [from, to) 与当前有效窗口 [r.Start(), r.Len()) 交集内的字节拷贝。
// 若 from >= to 或交集为空，返回 nil。
func (r *RingBuffer) Slice(from, to int64) []byte

// Start 返回当前仍保留在窗口内的最小有效下标：max(0, r.length - int64(len(r.buf)))。
func (r *RingBuffer) Start() int64

// Len 返回一维数组的当前逻辑总长度。
func (r *RingBuffer) Len() int64

// Cap 返回底层物理切片容量 cap(r.buf)（供内存上界单测断言 Cap() <= maxBytes）。
func (r *RingBuffer) Cap() int
```

#### `WriteAt(offset int64, p []byte)` 内部实现铁律

当写入区间 `[offset, offset + int64(len(p)))` 同时跨越“已淘汰区”“环内覆写区”与“末尾追加区”时，**必须严格按以下顺序执行**（先覆写、后追加，因为追加会推进 `head` 与 `Start()`）：

1. **空洞防御**：若 `offset < 0 || offset > r.length`，直接 `panic("RingBuffer.WriteAt: offset out of range")`。若 `len(p) == 0`，直接返回。
2. **跳过已滑出窗口的前缀**：若 `offset < r.Start()`，令 `skip = min(int64(len(p)), r.Start() - offset)`，`offset += skip`，`p = p[skip:]`。若 `len(p) == 0` 直接返回（纯窗口外过期位置覆写不改变 `r.length`）。
3. **阶段 A —— 环内原地覆写 `[offset, min(offset+int64(len(p)), r.length))`**：
   - 若 `offset < r.length`：计算重叠字节数 `ov = int(min(int64(len(p)), r.length - offset))`；
   - 将 `p[:ov]` 按物理下标映射 `physOf(offset)`（以当前逻辑容量 `size = len(r.buf)` 取模）最多分两段 `copy` 到 `r.buf` 中（**不改变 `r.length` 与 `r.head`**）；
   - `p = p[ov:]`。
4. **阶段 B —— 末尾追加 `p`（此时剩余部分起点恒为 `r.length`）**：
   - 若 `len(p) > 0`，执行与现网 `ProcBuffer.Write` 相同的**受控扩容与环形回绕追加**：
     - 更新 `r.length += int64(len(p))`；
     - 若 `len(p) >= r.maxBytes`：直接分配/复用 `r.maxBytes` 切片并拷贝 `p[len(p)-r.maxBytes:]`，置 `r.head = 0`；
     - 若 `len(p) <= r.maxBytes - len(r.buf)`：按精确所需容量 `need = len(r.buf) + len(p)` 扩容（**严禁裸 `append` 触发 Go 2x 超额分配，确保 `cap(r.buf) <= r.maxBytes`**），追加至末尾；
     - 否则（本次追加填满并回绕）：先将 `cap(r.buf)` 精确扩至 `r.maxBytes`，填满剩余空间后从 `r.head` 开始环形覆写并推进 `r.head = (r.head + w) % r.maxBytes`。

> **物理下标映射注意**：`physOf(offset)` 必须对当前有效长度 `size := len(r.buf)` 取模（`idx := (int64(r.head) + (offset - r.Start())) % int64(size)`），而非对 `r.maxBytes` 取模（未满环时 `r.head == 0` 且 `len(r.buf) < r.maxBytes`）。

---

### 3.2 Layer 2：`CRLineWriter`（`gtsp/src/api/cr_line_writer.go`）

#### 结构与接口

`CRLineWriter` 负责将含 `\r`、`\n` 的终端字节流翻译为对一维数组接口 `ByteArraySink` 的 `WriteAt` 调用：

```go
type ByteArraySink interface {
    WriteAt(offset int64, p []byte)
    Start() int64
    Len() int64
}

type CRLineWriter struct {
    lineStart int64 // 当前未换行行的逻辑起始偏移
    cursor    int64 // 当前写光标逻辑偏移
}
```

**核心不变量**：
- 任意操作前后恒有：`0 <= w.lineStart <= w.cursor <= sink.Len()`；
- 有效行起点（已定稿边界）：`w.Committed(sink) = max(w.lineStart, sink.Start())`（若单行超长导致 `lineStart` 滑出环外，滑出部分自动视同已定稿/已淘汰，`\r` 最远只退回 `sink.Start()`）。

#### 4 条状态转换规则（按段批量处理，零逐字节函数调用）

```go
var newlineByte = []byte{'\n'}
```

在 `w.Write(p []byte, sink ByteArraySink)` 中，通过扫描 `\r` 与 `\n` 将 `p` 切分为连续普通字节段与控制字符：

1. **普通字节段 `seg`（不含 `\r`、`\n` 的连续切片）**：
   - `sink.WriteAt(w.cursor, seg)`
   - `w.cursor += int64(len(seg))`
2. **遇到 `\r`**：
   - `w.cursor = max(w.lineStart, sink.Start())`（光标退回当前行首；不删字节、不缩减 `sink.Len()`）。
3. **遇到 `\n`**：
   - 无论 `w.cursor` 当前在行内哪个位置，直接在行尾 `sink.Len()` 处追加换行并定稿当前行：
   - `sink.WriteAt(sink.Len(), newlineByte)`
   - `w.lineStart = sink.Len()`
   - `w.cursor = w.lineStart`
4. **`w.Flush(sink ByteArraySink)`**：
   - `w.lineStart = sink.Len()`
   - `w.cursor = w.lineStart`
   - **纯赋值操作，天然 100% 幂等（重复调用不会双计任何字节）**。仅在进程 stdout/stderr 管道读到 EOF（`io.Copy` 返回后、关闭 `ioDone` 前）及 `ProcBuffer.Close()` 时调用；对仍在运行中的进程轮询 `process_output` 时绝不调用。

> **终端语义对齐说明**：
> - `abc\r\n`（含跨两次 `Write` 拆分 `\r` 与 `\n`）→ `\r` 令 `cursor=0`，`\n` 在行尾 `Len()=3` 处追加 `'\n'` → `abc\n`；
> - `10%\r50%\r100%\n` → 原地覆写后定稿为 `100%\n`；
> - 短行覆写长行 `hello\rHI\n` → `HIllo\n`（与真实终端 `\r` 不清行尾一致）。

---

### 3.3 Layer 3：`ProcBuffer`（`gtsp/src/api/process.go`）

#### 结构与常量

```go
const (
    DefaultHeadBytes     = 4 * 1024   // 4 KB：一维数组 [0, 4KB) 固定头部分片上限
    DefaultProcRingBytes = 512 * 1024 // 512 KB：尾部滑动环形窗口上限
    DefaultMaxProcBufferBytes = DefaultProcRingBytes // 历史兼容别名

    writeLockChunkBytes = 64 * 1024 // 大块写入分段持锁粒度（64 KB），防阻塞轮询
)

type ProcBuffer struct {
    MaxBytes     int // 覆盖 DefaultProcRingBytes（保留字段名，兼容现有全部单测）
    HeadMaxBytes int // 覆盖 DefaultHeadBytes（测试用）

    mu     sync.Mutex
    head   []byte       // 一维数组 [0, headMax) 的写透镜像（按需增长，cap <= headMax）
    ring   RingBuffer   // Layer 1：一维数组 [Start(), Len()) 的尾部滑动窗口
    writer CRLineWriter // Layer 2：\r/\n 行内光标状态机
    closed bool
}
```

#### 内部 `ByteArraySink` 实现：写透 `[0, headMax)` 与 `ring`

`ProcBuffer` 通过内部无锁 sink `procSink{b *ProcBuffer}` 实现 `ByteArraySink`：

- **`WriteAt(offset int64, p []byte)`**：
  1. 先归一 `if s := b.ring.Start(); offset < s { skip := min(int64(len(p)), s-offset); offset += skip; p = p[skip:] }`；
  2. **写透 `head` 分片（`[0, headMax)`）**：
     - 若 `headMax := b.headMaxBytes(); offset < int64(headMax) && len(p) > 0`：
       - 计算落在 `[0, headMax)` 内的字节数 `n := int(min(int64(len(p)), int64(headMax)-offset))`；
       - `end := int(offset) + n`；若 `cap(b.head) < headMax` 则初始化 `make([]byte, 0, headMax)`；若 `len(b.head) < end` 则扩长 `b.head = b.head[:end]`；
       - `copy(b.head[int(offset):end], p[:n])`。
  3. **写入尾环**：`b.ring.WriteAt(offset, p)`。
- **`Write(p []byte) (int, error)`**：
  - 将 `p` 按 `writeLockChunkBytes`（64 KB）分块；每块加锁 `b.mu.Lock()`，确保 `b.ring.maxBytes = b.maxBytes()`，调用 `b.writer.Write(chunk, procSink{b})`，然后释放锁。永远返回 `(len(p), nil)`。
- **`Flush()`**：
  - 加锁调用 `b.writer.Flush(procSink{b})`。在 `ProcessRegistry.NewProcess` 的 stdout/stderr `io.Copy` goroutine 退出时自动调用。

> **`head` 写透镜像的生命周期契约**：
> - 当 `lineStart < HeadMaxBytes`（前 4 KB 尚未换行越过）时，落在前 4 KB 内的 `\r` 覆写会实时写透更新 `b.head`（因此运行中 `execute_bash` 转后台若前 4 KB 含进度条，`Head` 展示当时的最新帧）；
> - 一旦 `lineStart >= HeadMaxBytes`，由于 `cursor = max(lineStart, Start()) >= HeadMaxBytes`，后续任何写入都绝不会再触碰 `[0, HeadMaxBytes)`，`b.head` 自然永久冻结定稿。

#### 四个快照结构体与读取接口（纯 bytes，零 UTF-8 逻辑）

```go
// BufferStats 供 include_output: false 与游标快照使用（零字节拷贝）。
type BufferStats struct {
    CommittedBytes int64 `json:"committed_bytes"` // 已换行（或已 EOF Flush）定稿的逻辑字节数
    TotalBytes     int64 `json:"total_bytes"`     // 含当前未换行尾巴的逻辑总字节数 (= ring.Len())
    StartOffset    int64 `json:"start_offset"`    // 尾环当前保留的最老逻辑偏移 (= ring.Start())
    PendingBytes   int64 `json:"pending_bytes"`   // 当前未换行尾巴字节数 (= TotalBytes - CommittedBytes)
    Overflow       bool  `json:"overflow"`        // StartOffset > 0
}

// HeadTailSnapshot 供 execute_bash 同步完成 / 超时转后台 / handover 使用。
type HeadTailSnapshot struct {
    Full        []byte // 当 !Split 时填充完整流 [0, TotalBytes)
    Head        []byte // 当 Split 时填充真头 [0, len(Head))（来自 b.head，<= 4 KB）
    Tail        []byte // 当 Split 时填充真尾 [TotalBytes-len(Tail), TotalBytes)
    Split       bool
    TotalBytes  int64
    StartOffset int64
    Overflow    bool
}

// TailSnapshot 供 process_output 默认模式 / tail_lines 使用。
type TailSnapshot struct {
    Data        []byte
    BeforeBytes int64 // Data[0] 之前的逻辑字节总数 (= TotalBytes - int64(len(Data)))
    TotalBytes  int64
    Overflow    bool
}

// ReadSliceResult 供 process_output 显式 offset 增量分页使用。
type ReadSliceResult struct {
    Data           []byte
    NextBaseOffset int64 // 本页 Data[0] 对应的精确逻辑偏移（无数据时回显请求 offset）
    CommittedBytes int64 // 当前可读的已定稿上界
    TotalBytes     int64 // 当前逻辑总字节数
    EvictedBytes   int64 // OffsetExpired 时被尾环淘汰的字节数 (= StartOffset - requestedOffset)
    PendingBytes   int64 // 尚未换行的尾巴字节数 (= TotalBytes - CommittedBytes)
    Overflow       bool
    OffsetExpired  bool  // requestedOffset < StartOffset
}
```

读取方法行为：

1. **`ReadHeadTail(headMaxBytes, tailMaxBytes int) HeadTailSnapshot`**（**保留双参签名**，兼容现有全部调用点与单测）：
   - 令 `headCap = min(headMaxBytes, b.headMaxBytes())`（若 `headMaxBytes <= 0` 取 `b.headMaxBytes()`），`total = b.ring.Len()`，`start = b.ring.Start()`，`overflow = start > 0`。
   - **完整流路径（`!Split`）**：若 `!overflow && total <= int64(headCap + tailMaxBytes)`，则 `Full = b.ring.Slice(0, total)`，`Split = false`。
   - **首尾分离路径（`Split = true`）**：
     - `hn = min(headCap, len(b.head))`，`Head = append([]byte(nil), b.head[:hn]...)`（**永远是 `[0, hn)` 的真正流开头**）；
     - `Tail = b.ring.Slice(total - int64(tailMaxBytes), total)`。
2. **`ReadTail(tailMaxBytes int) TailSnapshot`**：
   - 从 `b.ring` 末尾读取 `Data = b.ring.Slice(total - int64(tailMaxBytes), total)`；
   - `BeforeBytes = total - int64(len(Data))`，`TotalBytes = total`，`Overflow = start > 0`。
3. **`ReadFrom(offset int64, maxReadBytes int) ReadSliceResult`**：
   - **只读 `b.ring` 的已定稿区间 `[start, committed)`**（其中 `committed = b.writer.Committed(procSink{b})`）：
     - 若 `offset >= committed`：返回 `Data = nil`、`NextBaseOffset = offset`（原样回显，游标绝不倒退）、`OffsetExpired = false`；
     - 若 `offset < start`：置 `OffsetExpired = true`、`EvictedBytes = start - offset`、`NextBaseOffset = start`，读取 `b.ring.Slice(start, min(start + int64(maxReadBytes), committed))`；
     - 若 `start <= offset < committed`：`NextBaseOffset = offset`，读取 `b.ring.Slice(offset, min(offset + int64(maxReadBytes), committed))`。
4. **`Stats() BufferStats`**：
   - 零拷贝返回 `CommittedBytes`、`TotalBytes`、`StartOffset`、`PendingBytes = TotalBytes - CommittedBytes`、`Overflow = StartOffset > 0`。

---

### 3.4 Layer 4：`OutputRenderer` 与工具契约（`gtsp/src/tools/output_render.go`）

将原本混在 `execute_bash.go` 后半段的裁剪、UTF-8 边界与 Marker 渲染逻辑抽离至同包（`package tools`）的独立文件 `gtsp/src/tools/output_render.go`。**Layer 4 只负责纯文本渲染，不触碰游标推进**。

#### 预算常量调整

| 常量 | Phase 1 旧值 | v2 新值 | 说明 |
|---|---|---|---|
| `maxOutputBytes` | `50 * 1024` (50 KB) | **`20 * 1024` (20 KB)** | 单流上限，双流合计 ≤ 40 KB，节省 60% 上下文 |
| `defaultOutputLines` | `1000` | **`300`** | `execute_bash` 与 `process_output` 默认行数上限 |
| `maxTailLines` | `1000` | **`1000`** | 显式传 `tail_lines` 时的最大允许行数（仍受 20 KB 约束，先到先停） |
| `headMaxBytes` | `~10 KB` (20%) | **`4 * 1024` (4 KB)** | 与 `api.DefaultHeadBytes` 对齐 |
| `headMaxLines` | `200` | **`80`** | 保留开头关键上下文（命令、版本、首批报错） |
| `tailMaxLines` | `800` | **`220`** | 保留尾部核心结果与错误栈 |
| `markerBudget` | `256` B | **`256` B** | 单遍预算预留 |
| `tailWindowBytes` | `64 * 1024` | **`32 * 1024` (32 KB)** | ≥ `20 KB + 256 B`，单次拷贝更轻 |

#### 四种模式的渲染与游标契约

1. **Head+Tail 模式（`execute_bash` 同步完成 / 超时转后台 / handover）**
   - 调用 `snap := b.ReadHeadTail(headMaxBytes, tailWindowBytes)`。
   - **快速路径**：若 `!snap.Split` 且 `len(splitLines(full)) <= defaultOutputLines (300)` 且 `len(full) <= maxOutputBytes (20 KB)`，直接原样返回 `full`（`clipped = false`）。
   - **截断路径**（`clipped = true`，无论是否 `overflow` 走同一套区间防重叠逻辑）：
     - 源切片：`headSrc, tailSrc := snap.Head, snap.Tail`；若 `!snap.Split` 则 `headSrc, tailSrc = snap.Full, snap.Full`；
     - `avail := maxOutputBytes - markerBudget`；
     - `head`：从 `headSrc`（真正的流开头 `[0, ...)`）取至多前 `80` 行，字节不超过 `4 KB`（超字节时终点做一次 `utf8FloorByteLen`）；
     - `tail`：从 `tailSrc` 取至多后 `220` 行，字节不超过 `avail - len(head)`（**若 `head` 未用满 4 KB，剩余预算自然让给 `tail`**；超字节时起点做一次 `utf8CeilStart`）；
     - **区间防重叠与省略/淘汰量精确分离**（兼容刚溢出 `StartOffset < len(head)` 及微环单测 `MaxBytes < HeadMaxBytes`）：
       ```go
       headEnd := int64(len(head))
       tailStart := snap.TotalBytes - int64(len(tail))
       if tailStart < headEnd {
           tail = tail[headEnd-tailStart:]
           tailStart = headEnd
       }
       omitted := tailStart - headEnd // 恒 >= 0：真头与真尾之间被省略的总字节数
       evicted := int64(0)
       if snap.StartOffset > headEnd {
           evicted = snap.StartOffset - headEnd // 真正从尾环淘汰且不在 head 中的字节数
       }
       ```
     - **Marker 文案（永远位于真头与真尾之间）**：
       - 当 `evicted == 0`：`... (<omitted> bytes omitted) ...`
       - 当 `evicted > 0`：`... (<omitted> bytes omitted; <evicted> bytes evicted by buffer) ...`
   - **转后台 / handover 游标**：`BashBackgroundResult` 与 handover 返回的 `stdout_offset` / `stderr_offset` 统一在渲染前取 `Stats().CommittedBytes`（确保未换行进度条在后续换行定稿后可被 `process_output` 完整读到）。

2. **Tail 模式（`process_output` 默认模式 / 显式 `tail_lines`）**
   - **游标快照（先快照、后渲染）**：在渲染前读取 `stats := buf.Stats()`，返回的 `stdout_offset` / `stderr_offset` 取 **`stats.CommittedBytes`**（若末尾有未换行半行，本次画面实时展示该半行，游标停在该行行首；待该行定稿后增量续读会完整交付定稿行——宁可重复交付一行，也不因游标超前而静默丢失 `\r` 覆盖后的最终帧）。
   - `targetLines`：默认 `300`，显式传 `tail_lines` 时取 `min(tail_lines, 1000)`（与 20 KB 双约束、先到先停）。
   - 调用 `ReadTail(tailWindowBytes)`，取至多最后 `targetLines` 行且 ≤ `budget`（超字节时起点做 `utf8CeilStart`，跳过字节计入 `before`，`clipped = hasByteTrunc`）。
   - 若 `before > 0`，顶部前置 `... (<before> bytes earlier output omitted/evicted) ...\n`。

3. **Prefix / Head 模式（`process_output` 显式传 `stdout_offset` / `stderr_offset` 增量分页）**
   - `avail := maxOutputBytes - markerBudget`。
   - 调用 `res := b.ReadFrom(offset, avail)`（**纯 bytes 读取，去掉现网的 `-utf8.UTFMax` 余量**）。
   - 若 `offset >= res.CommittedBytes`：返回 `text = ""`、`next = offset`、`clipped = false`、`hasMore = false`、`pendingBytes = res.PendingBytes`。
   - 在 `res.Data` 中按 `\n` 扫描至多 `defaultOutputLines`（300）行得 `delivered`。
   - 仅当 `delivered == len(res.Data)` 且 `res.NextBaseOffset + int64(delivered) < res.CommittedBytes`（后面还有未读定稿字节、本页可能切在多字节 UTF-8 字符中间）时，对**页尾**做一次 `utf8FloorByteLen`（最多回退 0–3 字节；若回退为 0 则保持 `delivered = len(res.Data)` 确保游标严格前进）。
   - `next = res.NextBaseOffset + int64(delivered)`，`hasMore = next < res.CommittedBytes`，`clipped = res.OffsetExpired`。
   - Marker：
     - 若 `res.OffsetExpired`：顶部加 `... (<res.EvictedBytes> bytes evicted by buffer before this point) ...\n`；
     - 若 `hasMore`：尾部加 `\n... (<res.CommittedBytes - next> bytes remaining in buffer) ...`。

4. **Status 模式（`include_output: false`）**
   - 调用 `stats := buf.Stats()` 零拷贝返回，推进游标到 `max(passedOffset, stats.CommittedBytes)`，带出 `PendingBytes`。

#### `ProcessOutputResult` 状态字段与四模式真值表

为避免模型依赖解析 marker 字符串判断“是否还有下一页”或“为何运行中 `offset` 模式读到空”，在 `ProcessOutputResult` 中新增两个轻量 `omitempty` 字段：
- `HasMore bool`（`json:"has_more,omitempty"`）：显式 `offset` 分页下当 `next_offset < committed_bytes` 时为 `true`；
- `StdoutPendingBytes int64` / `StderrPendingBytes int64`（`json:"stdout_pending_bytes,omitempty"` / `json:"stderr_pending_bytes,omitempty"`）：当前尚未换行定稿的尾巴字节数（`TotalBytes - CommittedBytes`）。当 `offset` 模式读到空且 `*_pending_bytes > 0` 时，表示有未换行输出（如交互式 prompt 或进度条）暂未定稿，可改用默认 Tail 模式查看。

| 模式 | 返回的 `*_offset` | `truncated`（单流贡献） | `*_overflow` | `*_offset_expired` | `has_more` | `*_pending_bytes` |
|---|---|---|---|---|---|---|
| **Head+Tail** (`execute_bash`) | `CommittedBytes`（转后台/handover） | `clipped \|\| overflow` | `StartOffset > 0` | — | — | — |
| **Tail** (`process_output` 默认/`tail_lines`) | `CommittedBytes`（渲染前快照） | `hasByteTrunc \|\| overflow` | `StartOffset > 0` | `false` | `false` | `TotalBytes - CommittedBytes` |
| **Prefix** (`process_output` 显式 `offset`) | `NextBaseOffset + delivered`（越界原样回显） | **`offset_expired \|\| overflow`**（无损翻页恒为 `false`） | `StartOffset > 0` | `offset < StartOffset` | `next < CommittedBytes` | `TotalBytes - CommittedBytes` |
| **Status** (`include_output: false`) | `max(passedOffset, CommittedBytes)` | `overflow` | `StartOffset > 0` | `false` | `false` | `TotalBytes - CommittedBytes` |

---

## 4. 新旧方案对比

| 维度 | Phase 1 现状 | v2 四层正交架构 |
|---|---|---|
| **架构分层** | 单类混杂物理环 + UTF-8 对齐；`execute_bash.go` 混杂进程控制与渲染 | **Layer 1 `RingBuffer`（一维数组）→ Layer 2 `CRLineWriter`（行光标）→ Layer 3 `ProcBuffer`（协调+写透头）→ Layer 4 `OutputRenderer`（纯渲染）** |
| **Head 真实性** | `overflow` 后是倒数 512 KB 的腰部残片，且 marker 错位 | `[0, 4KB)` 写透分片 `headBuf`，**永远是真正的流开头**，`omitted` 与 `evicted` 严格分离 |
| **`\r` 进度条处理** | 原样堆积，易冲爆 512 KB 环缓冲并占满返回 | `CRLineWriter` 仅维护 `lineStart/cursor` 两个 `int64` 下标，调 `WriteAt(cursor, seg)` 原地覆写，不冲爆缓冲 |
| **默认上下文消耗** | 单流 50 KB / 1000 行（双流最高 100 KB） | 单流 **20 KB / 300 行**（双流最高 40 KB），节省 60% 上下文 |
| **UTF-8 处理** | 缓冲层起点跳过 + 终点裁切 + 扩读 3 B + `SkippedBytes` | 缓冲层**纯 bytes（零 UTF-8 代码）**；输出层按 `\n` 切 + 仅切点处 `utf8Floor`/`utf8Ceil` |
| **翻页与未换行感知** | `truncated` 在按行/按字节分页间语义冲突；未换行尾巴无信号 | 无损分页 `truncated=false` + 显式 `has_more`；未换行尾巴暴露 `*_pending_bytes` |

---

## 5. 实施与测试清单

- [ ] **Layer 1：新增 `gtsp/src/api/ring_buffer.go`**
  - 实现 `RingBuffer`（`WriteAt`、`Append`、`Slice`、`Start`、`Len`、`Cap`）；
  - 严守“先覆写重叠段、后追加超出段”与“受控扩容 `Cap() <= maxBytes`”两条铁律。
- [ ] **Layer 2：新增 `gtsp/src/api/cr_line_writer.go`**
  - 实现 `ByteArraySink` 接口与 `CRLineWriter`（`Write`、`Flush`、`Committed`）。
- [ ] **Layer 3：改造 `gtsp/src/api/process.go`**
  - 用 `RingBuffer` + `CRLineWriter` + `[0, 4KB)` 写透 `head` 重构 `ProcBuffer`（64 KB 分块持锁写入）；
  - 删除 `alignCeilLocked`、`trimPartialRuneSuffix`、`SkippedBytes` 及 `ReadFrom` 扩读逻辑；
  - 保留 `MaxBytes` 字段与双参 `ReadHeadTail(headMaxBytes, tailMaxBytes int)` 签名；
  - 在 `ProcessRegistry.NewProcess` 的 I/O copy goroutine 结束时（`close(ioDone)` 前）调用 `stdout.Flush()` / `stderr.Flush()`。
- [ ] **Layer 4：新增 `gtsp/src/tools/output_render.go` 并改造 `execute_bash.go` / `process_output.go`**
  - 抽离 `renderHeadTail`、`renderTail`、`renderPrefix` 及 UTF-8 / 行切分辅助函数至 `output_render.go`；
  - 更新预算常量为 `20 KB / 300 行`（`maxTailLines = 1000`、`headMaxBytes = 4 KB`、`headMaxLines = 80`、`tailMaxLines = 220`、`tailWindowBytes = 32 KB`）；
  - `execute_bash.go` 调用 `b.ReadHeadTail(headMaxBytes, tailWindowBytes)`，转后台与 handover 游标取 `Stats().CommittedBytes`，更新 `executeBashDescription()`（`:136`）；
  - `process_output.go` 游标统一基于 `CommittedBytes`，`ProcessOutputResult` 增加 `HasMore`、`StdoutPendingBytes`、`StderrPendingBytes`，同步更新 `ProcessOutputSchema` 描述中的 4 处硬编码（`:37`、`:42`、`:43`、`:80`）。
- [ ] **规范同步**
  - 更新 `spec/tools/execute_bash.md` 与 `spec/tools/process_output.md`（上限值、真头+真尾 marker、`total_bytes` 逻辑可见量语义、`CommittedBytes` 游标重读取舍、四模式真值表）。
- [ ] **单元测试与 E2E 测试（含现有冲突单测迁移）**
  - **差分/模型测试（`proc_buffer_test.go`）**：随机生成含 `\r`、`\n`、`\r\n`、跨块拆分、>512 KB 超长单行、EOF 未换行的字节流，同时喂给 `ProcBuffer` 与纯一维 `[]byte` 参考模型，断言：① `[0, min(4KB, Len()))` 与 `head` 逐字节相等；② `[Start(), Len())` 与 `ring.Slice(Start(), Len())` 逐字节相等；③ `Start() <= CommittedBytes <= TotalBytes` 与 `ring.Cap() <= maxBytes` 恒成立；
  - **真头写透与定稿测试**：验证 `lineStart < 4KB` 期间 `\r` 覆写实时更新 `Head`，`lineStart >= 4KB` 后 `\r` 覆写不再改变 `Head`，且 >512 KB 溢出后 `ReadHeadTail` 返回真头 + 位置正确的 `omitted/evicted` marker（含 `StartOffset < len(head)` 及 `MaxBytes=64` 微环防重叠断言）；
  - **未换行尾巴与 `Flush()` 幂等测试**：运行中未换行进度条在 `ReadTail` 实时可见、在 `ReadFrom` 返回 `Data=nil` 且 `PendingBytes > 0`；连续调用 `Flush(); Flush()` 后 `CommittedBytes == TotalBytes` 不双计且 `ReadFrom` 完整可读；
  - **现有测试同步迁移**：更新 `gtsp/test/unit/process_output_protocol_test.go`（`:133` 无损按行分页 `Truncated=false` + `HasMore=true`、`:157-160` 20KB/300行常量、`:676` `"20 KB"` 描述断言）及 `gtsp/test/e2e/process_test.go`；
  - **并发竞态测试**：`go test -race ./...` 全量通过。
