# 工具规格：grep_search (内容检索)

## 1. 功能目标
提供高性能的代码检索能力。通过 `grep_search` 快速在代码库中定位特定内容，减少代理通过 `read_file` 盲目读取文件内容的行为。支持“上下文预览”以快速建立对代码逻辑的理解，同时严格控制输出大小以保护上下文窗口。

## 2. 核心功能
*   **高性能驱动**：后端集成高效检索算法，确保在大型项目中实现毫秒级响应。
*   **搜索模式切换**：支持字面量字符串（Fixed Strings）和正则表达式（Regex）切换。
*   **智能上下文**：不仅返回匹配行，还支持返回前后 N 行（`context`/`before`/`after`），帮助代理在不打开文件的情况下理解逻辑。
*   **输出保护机制**：
    *   **全局最大匹配数**：防止搜索词过于泛滥（如搜索 `err`）导致返回数万行。
    *   **单文件最大匹配数**：防止在单个巨大的日志或生成的代码文件中产生过多干扰。

## 3. 参数定义 (JSON)
*   **`pattern`** (string, 必填): 搜索关键词或正则表达式。
*   **`path`** (`string | null`, 可选): 指定搜索的子目录，默认为工作区根目录（`.`）。返回的匹配路径相对于该目录。
*   **`include_pattern`** (`string | null`, 可选): Glob 过滤，仅搜索匹配的文件（如 `*.go`、`*.{ts,tsx}`、`src/**/*.ts`）。支持大括号 `{a,b}` 与 `**`；不含 `/` 的模式按文件名匹配，含 `/` 的模式按相对 `path` 的路径匹配。
*   **`exclude_pattern`** (`string | null`, 可选): Glob 排除匹配的文件或路径（如 `*_test.go`、`*.{min.js,map}`、`dist/**`）。支持大括号 `{a,b}` 与 `**`；不含 `/` 的模式按文件名匹配，含 `/` 的模式按相对 `path` 的路径匹配。
*   **`fixed_strings`** (`boolean | null`, 可选): 为 `true` 时，将 `pattern` 视为字面量字符串；为 `false` 时视为正则。默认 `false`。
*   **`case_sensitive`** (`boolean | null`, 可选): 是否区分大小写，默认 `false`。
*   **`context`** (`integer | null`, 可选): 返回匹配行周围的上下文行数。
*   **`total_max_matches`** (`integer | null`, 可选): 全局返回的最大匹配数量（默认 100）。
*   **`max_matches_per_file`** (`integer | null`, 可选): 单个文件内返回的最大匹配数量（默认 10）。
*   整数字段接受等值写法（`2.0` / `2e0` / `1.5e1`）：校验前会无损转换为十进制整数字面量再交给 handler；非整数（`2.5`）与超出 Go `int` 范围的值拒绝（`protocol/invalid_params`）。详见 `spec/Protocol.zh.md` §4.2.1。

## 4. 默认排除规则
为了提高性能并避免干扰，以下目录和文件类型在默认情况下会被忽略：

### 默认忽略的目录
`.git/`, `.hg/`, `.svn/`, `node_modules/`, `__pycache__/`, `.venv/`, `venv/`, `.tox/`, `dist/`, `build/`, `.idea/`, `.vscode/`

### 默认忽略的文件类型
*   **编译/二进制产物**: `.pyc`, `.pyo`, `.pyd`, `.class`, `.jar`, `.o`, `.a`, `.so`, `.dylib`, `.dll`, `.exe`
*   **压缩包**: `.zip`, `.tar`, `.gz`, `.bz2`, `.xz`, `.rar`
*   **媒体文件**: `.png`, `.jpg`, `.jpeg`, `.gif`, `.bmp`, `.ico`, `.svg`, `.mp3`, `.mp4`, `.mov`, `.avi`
*   **文档**: `.pdf`, `.doc`, `.docx`, `.xls`, `.xlsx`

## 5. 返回值格式
*   **`matches`** (array): 匹配项列表。
    *   **`file_path`** (string): 文件路径。
    *   **`line_number`** (integer): 行号。
    *   **`content`** (string): 匹配行内容。
    *   **`context`** (array of string, 可选): 上下文行内容。
*   **`content`** 与 **`context`** 中的超长行：按 Unicode 字符计数，超过 2000 个字符的行整行替换为省略提示（正好 2000 个字符不替换）。超长的命中行替换为 `[Omitted long matching line]`；超长的上下文行替换为 `[Omitted long context line]`。如果 `context` 中的某个超长行本身是命中行，同样使用 `[Omitted long matching line]`。任意长度的行都会被完整搜索，超长行不会导致同一文件中的命中丢失。仅发生这种替换时，`truncated` 不会因此变为 `true`。
*   **`truncated`** (boolean): 结果不完整时为 `true`：达到 `total_max_matches`、达到总返回大小上限 20 KB（20480 字节，按结果 JSON 的字节数计），或某个文件无法打开或未能完整读取。文件读取失败时，该文件中已找到的命中和其他文件的命中仍会返回。
