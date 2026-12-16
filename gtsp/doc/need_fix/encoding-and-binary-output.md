# 编码与非 UTF-8 字节处理问题梳理

> **状态**：`read_file` / `edit` / `write_file` 文本编码与截断已修复（见 `improve.md`）；`grep_search` 与进程输出部分保留待办（D3 涉及 `read_file`/`edit`/`write_file` 的编码往返已查证并修复）
> **更新日期**：2026-12-17

---

## 一、第一性原理：本质矛盾是什么？

TSP 工具集横跨两个数据模型完全不同的世界：

1. **操作系统层是「无标签的原始字节流（`[]byte`）」**
   - 磁盘文件、子进程管道（`stdout` / `stderr`）本质上只存储和搬运字节，**自身不携带编码元数据**（除少数带 BOM 的文件外）。
   - 实际字节编码取决于历史文件格式（UTF-8、GBK/GB18030、Big5、Shift-JIS、UTF-16LE/BE、Latin-1 等）、运行环境（Unix 的 `LANG`/`LC_*`，Windows 的活动代码页如 CP936），或者干脆是非文本的二进制数据。
2. **TSP 协议与大模型层是「严格的 UTF-8 文本（JSON `string`）」**
   - TSP 基于 JSON（RFC 8259）通信，协议字段只能承载合法的 Unicode 字符序列。
   - Go 标准库 `encoding/json` 在序列化 `string` 时，遇到任何不构成合法 UTF-8 的字节，都会**静默、不可逆地替换为 `U+FFFD`（``，UTF-8 编码 `EF BF BD`，1 字节膨胀为 3 字节）**。

**推论**：在「原始字节 `[]byte`」进入「JSON `string`」的边界上，如果工具层既不做**编码转换（Codec）**，也不做**可逆转义回退（如 `\xNN` / Base64）**，那么只有两种结局——要么被粗暴拦截报错，要么在 JSON 层发生静默的数据损坏（变成 ``），导致 Agent 读不懂、搜不到、改不了。

---

## 二、Agent 使用时遇到的具体问题

以下按 Agent 在实际调用工具时会遭遇的现象逐条归纳，并给出对应的代码根因。

### 问题 1：读取非 UTF-8 文本文件时，被误判为二进制文件直接拒读

- **Agent 看到的现象**：
  调用 `read_file` 读取 GBK / Big5 / Shift-JIS 编码的源码或日志，或读取 UTF-16LE 文件（例如 Windows PowerShell 5.1 默认 `>` 重定向生成的文件）时，拿不到任何内容，直接收到报错：
  `file appears to be binary and cannot be read as text`。
- **原因**：
  1. `gtsp/src/tools/read_file.go` 的 `isBinary` 读取文件前 512 字节做启发式检查：
     - 只要包含任意 `0x00` 字节（UTF-16 / UTF-32 文本必然包含），立即判定为二进制；
     - 只要前 512 字节内 `utf8.DecodeRune` 解码失败的单字节数 `> 10`（超过约 5 个 GBK 汉字即触发），立即判定为二进制。
  2. 实现上将「非 UTF-8 编码文本」直接等同于「二进制文件」，既没有识别 BOM，也没有结合编码参数做解码尝试。

---

### 问题 2：显式传入 `encoding` 参数读写文件时，参数静默失效

- **Agent 看到的现象**：
  Agent 根据 `read_file` 和 `write_file` 的 Schema 说明显式传入 `encoding`（如 `{"file_path": "a.txt", "encoding": "gbk"}`）：
  - 调用 `read_file` 时，依然报错 `file appears to be binary` 或返回乱码；
  - 调用 `write_file` 时，依然按 UTF-8 字节写入磁盘，覆盖破坏原文件的目标编码；
  - 即便传入不存在的编码名（如 `"encoding": "invalid"`）也不会报错，Agent 误以为编码参数已生效。
- **原因**：
  `read_file.go`（`ReadFileParams.Encoding`）与 `write_file.go`（`WriteFileParams.Encoding`）仅在参数结构体、JSON Schema 和协议文档（`spec/tools/read_file.md`、`spec/tools/write_file.md`）中声明了 `encoding` 字段，但 `ReadFileHandler` 和 `WriteFileHandler` 的实现中**完全没有读取、校验或使用该字段**，底层没有任何转码逻辑。

---

### 问题 3：遇到解码失败的字节时，Agent 只看到不可逆的 ``，没有字符串编码回退

- **Agent 看到的现象**：
  在以下场景中，Agent 拿到的文本会出现大量 ``（`U+FFFD`）：
  - `read_file` 读取「前 512 字节主要是 ASCII、512 字节之后才有 GBK 中文」或「前 512 字节内非 UTF-8 字节 `≤ 10`」的文件；
  - `execute_bash` / `process_output` 执行产生非 UTF-8 输出的命令（如 `LC_ALL=zh_CN.GBK`、Windows CP936 原生命令输出中文，或命令输出含少量二进制字节）；
  - `grep_search` 用 ASCII 关键词命中了含非 UTF-8 注释的代码行。
  Agent 无法从 `` 得知原始字节到底是什么（例如 `\xd6\xd0` 和 `\xba\xc3` 都会变成相同的 ``），响应中也没有任何诊断字段提示「发生了非 UTF-8 字节损坏」，极易误判为文件本身存的就是乱码或输出被截断。
- **原因**：
  1. **缺少可逆回退表示**：各工具在组装返回结果时，均直接将原始 `[]byte` 转为 Go `string`，对解码失败的字节没有回退为可逆的字符串表示（例如 `\xNN` 十六进制转义），也没有附带编码状态元数据。
  2. **JSON 序列化有损替换**：结果进入 `encoding/json` 序列化时，所有非法 UTF-8 字节被统一替换成 `U+FFFD`（`EF BF BD`），信息永久丢失。
  3. **子进程默认环境放大了触发率**：`gtsp` 启动 shell 时未设置 `LANG` / `LC_*`（Unix 下退化为 `C` locale，Windows 下受系统默认代码页影响），使 locale 敏感工具更容易吐出非 UTF-8 字节。

---

### 问题 4：对含非 UTF-8 字符的文件先 `read_file` 再 `edit`，匹配失败或造成混合编码

- **Agent 看到的现象**：
  Agent 用 `read_file` 读出某段代码（其中非 UTF-8 字符已变成 ``），复制该片段作为 `old_string` 调用 `edit` 时，收到报错：
  `could not find old_string in file. Ensure exact match including whitespace`。
  若 Agent 绕开乱码行、只匹配相邻的纯 ASCII 行并写入带中文的 `new_string`，修改虽能成功，但磁盘文件会变成「原有 GBK + 新增 UTF-8」的混合损坏编码。
- **原因**：
  1. `read_file` 给 Agent 的文本已被 JSON 层替换为 `U+FFFD`（`EF BF BD`），而 `edit.go`（`EditHandler`）通过 `os.ReadFile` 读取磁盘上的原始字节与 `old_string` 做逐字节匹配（`strings.Count`），两边字节序列不一致，必然匹配失败。
  2. `edit` 工具本身既无 `encoding` 参数，也不感知原文件编码，写入的 `new_string` 永远是 UTF-8 字节。

---

### 问题 5：用 `grep_search` 搜索非 UTF-8 文件中的非 ASCII 词条时静默漏检

- **Agent 看到的现象**：
  工作区存在 GBK 或 UTF-16 编码的源码/配置文件，Agent 调用 `grep_search` 搜索中文关键词，返回 `matches: []`（0 命中且无任何告警），导致 Agent 误判项目中不存在相关逻辑。
- **原因**：
  `grep_search` 接收的 `pattern` 来自 JSON 请求，固定为 UTF-8 编码；而 `gtsp/src/tools/grep_search.go` 的 `searchInFile` 直接用 `bufio.Scanner` 按文件原始字节与 UTF-8 的 `pattern` 匹配，未做任何编码识别或转换，非 ASCII 字符字节完全对不上。

---

### 问题 6：按字节截断或跨页对齐时，把合法字符切碎或静默跳过非法字节

- **Agent 看到的现象**：
  1. **合法 UTF-8 大文件截断尾部出现 ``**：不传行号全量 `read_file` 一个 `> 25 KB` 的合法 UTF-8 多语言文件时，返回的约 1 KB 内容末尾可能出现半个字符变成的 ``。
  2. **`process_output` 分页读取时跨页字节丢失**：命令输出包含非 UTF-8 数据且跨越多页（每页约 50 KB）时，翻页边界处的若干 continuation 字节（`0x80`–`0xBF`）会在下一页被静默跳过（包括流开头若有 `> 50 KB` 的连续 continuation 字节，第二页起剩余部分会被整段跳过）。
- **原因**：
  1. `read_file.go` 的 `appendNumberedLine` 在达到 `truncatedReturnBytes`（1024 B）上限时，直接做字节切片 `line[:avail]`，没有回退到合法 UTF-8 rune 边界，切断的多字节字符残片在 JSON 序列化时变成 `U+FFFD`。
  2. `gtsp/src/api/process.go` 的 `ProcBuffer.alignCeilLocked` 虽已修复 `offset == 0` 流起点不跳过 continuation 字节（`22231ff`），但在显式翻页（`offset > 0`）时为防止合法 UTF-8 跨页切半个字符，仍会跳过页首连续的 `0x80`–`0xBF`；若原始流在该位置本就是非 UTF-8 字节，这些字节既不在上一页完整呈现，也在下一页被跳过。

---

### 问题 7：缺少读取原始字节的兜底手段，现有文档提示与实际行为矛盾

- **Agent 看到的现象**：
  当命令输出二进制或未知编码数据时，`spec/tools/process_output.md` 提示 Agent「不要走 stdout，应写文件再用 `read_file` 读取，或用 `base64`」；但 Agent 一旦真把数据写成文件并调用 `read_file`，立刻触发问题 1 被 `isBinary` 拒绝读取，只能被迫再次调用 `execute_bash` 运行 `base64` / `xxd` / `python` 自救。
- **原因**：
  除图片专用的 `read_image` 外，工具集没有提供通用的二进制/原始字节读取模式（或转义回退模式），而 `process_output.md` 的规避建议忽略了 `read_file` 会拦截二进制及非 UTF-8 文件的事实。

---

## 三、后续解决方向（约束与分层参考）

文件类工具与进程流式工具的契约约束不同，设计时应拆开处理：

1. **文件类工具（`read_file` / `write_file` / `edit` / `grep_search`）：无字节游标包袱，适合直接补齐编码能力**
   - **真正实现 `encoding` 参数**：基于 `golang.org/x/text/encoding` 支持显式指定常见编码（UTF-8、UTF-16LE/BE、GBK/GB18030、Big5、Shift-JIS、ISO-8859-1 等），传入未知编码名时明确报错。
   - **BOM 优先 + 区分「非 UTF-8 文本」与「二进制」**：先检测 UTF-8 / UTF-16 / UTF-32 BOM；无 BOM 且非合法 UTF-8 时，先区分含 `\x00`/控制字符的真二进制与高字节编码文本。
   - **解码失败的可逆回退与明确提示**：未指定 `encoding` 且遇到非法 UTF-8 字节时，要么在返回结构中给出明确的编码告警/疑似编码提示并引导 Agent 传 `encoding` 重读，要么对局部坏字节采用可逆转义（如 `\xNN`）而非任由 JSON 变成不可逆的 ``；`edit` 需能保持原文件编码写回。
   - **修正截断边界**：`read_file` 的 `appendNumberedLine` 在字节截断时退回到 UTF-8 rune 边界。

2. **进程输出工具（`execute_bash` / `process_output`）：受限于原始字节分页游标，不宜默认自动转码**
   - **核心约束**：`stdout_offset`、`EvictedBytes` 与 512 KB 环形缓冲区容量均以**原始字节数**为契约；若在缓冲区或输出层默认转码（如 GBK 2 B → UTF-8 3 B），会导致字节数膨胀、游标错位及跨页切字。
   - **可行分层**：
     - **L0（零契约风险，优先）**：只检测不转码——当输出含非 UTF-8 字节时，在结果中增加诊断字段（如 `stdout_encoding_hint: "non-utf8"` 或非法字节计数），避免 Agent 把 `` 误判为截断或原文字面量；同时修正 `spec/tools/process_output.md` 中「写文件再用 `read_file` 读二进制」的矛盾建议（改为引导 `base64` / `xxd` 或专用工具）。
     - **L1（按需显式转码）**：仅在调用方显式传参请求转码，或明确约定游标仍指向原始字节流的前提下提供转码能力。
     - **平台实测补齐**：Windows 下默认代码页（CP936）、PowerShell 重定向与内置 shell 的实际输出编码行为需在 Windows 环境专项验证。
