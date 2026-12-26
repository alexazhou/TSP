# 工具规格：read_file (文件读取)

## 1. 功能目标
安全、高效地读取本地文件内容。通过引入“切片读取”机制，解决代理无法处理超过上下文窗口限制的大文件的问题。

返回的 `content` 每行带**行号前缀**（`%4d│` 格式，如 `"   12│code"`），便于模型引用具体行号进行推理或构造 `edit` 调用。

## 2. 核心功能效果
*   **切片读取 (Line-based Slicing)**：支持通过 `start_line` 和 `end_line` 参数只读取文件的特定部分。这是阅读大型源码库或日志文件的唯一安全方式。
*   **大小与编码保护**：最大支持 **16MB** 文本文件（超出返回 `resource/too_large`）；未指定范围（全量读取）时，文件超过 **25KB** 仅返回开头约 **1KB**（按 UTF-8 rune 边界对齐，截断提示中的文件字节数仍为原始 `info.Size()`），并置 `truncated: true` 附加提示；非全量截断路径下单行超过 **2000** 个 Unicode 字符会按 rune 边界截断并置 `truncated: true`。
*   **严格编码与二进制保护**：默认按严格 UTF-8 校验，拒绝非法 UTF-8 字节与前 512B 二进制文件；支持显式 `encoding`（`utf-8` / `utf-16le` / `utf-16be` / `gbk` / `gb2312` / `gb18030` / `windows-1252` / `cp1252` / `iso-8859-1` / `latin1`）并做无损往返校验。
*   **格式支持**：支持读取文本、Markdown、JSON 以及图片/PDF（如果底层模型支持多模态）。

## 3. 参数定义 (JSON)
*   **`file_path`** (string): 文件的绝对路径。
*   **`start_line`** (`integer | null`, 可选): 读取的起始行号（从 1 开始）。
*   **`end_line`** (`integer | null`, 可选): 读取的结束行号（闭区间）。
*   **`encoding`** (`string | null`, 可选): 文件编码格式，默认 `utf-8`。支持 `utf-8` (`utf8`)、`utf-16le`、`utf-16be`、`gbk` (`gb2312`)、`gb18030`、`windows-1252` (`cp1252`)、`iso-8859-1` (`latin1`)；不接受裸 `utf-16`。
*   整数字段接受等值写法（`2.0` / `2e0` / `1.5e1`）：校验前会无损转换为十进制整数字面量再交给 handler；非整数（`2.5`）与超出 Go `int` 范围的值拒绝（`protocol/invalid_params`）。详见 `spec/Protocol.zh.md` §4.2.1。

## 4. 返回值 (JSON)

```json
{
  "file_path": "src/main.go",
  "content": "   1│package main\n   2│\n   3│import (\n   4│    \"fmt\"\n",
  "total_lines": 171,
  "start_line": 1,
  "end_line": 50,
  "encoding": "utf-8"
}
```

*   **`content`**：读取范围内每行都以 `%4d│` 前缀标注**文件实际行号**（如 `"   12│code"`），方便模型引用具体行。
*   **`total_lines`**：文件总行数。
*   **`start_line` / `end_line`**：本次实际返回的行区间（1-based）。
*   **`truncated`**：全量读取超过 25KB 或单行超过 2000 字符时置 `true`；否则省略。
*   **`encoding`**：实际使用的归一化编码名（如 `"utf-8"`、`"gbk"`）。

> **edit 提示**：行号前缀仅用于引用定位。调用 `edit` 时，`old_string` 使用**不带前缀**的纯净文本。
>
> **截断提示**：全量读取大文件后，`content` 末尾会追加一行说明（如 `... (file truncated: first 1024 of 51200 bytes shown; ...)`），模型应据此改用 `start_line`/`end_line` 或 `grep_search` 分页。

## 5. 错误处理
| 条件 | 错误信息 |
|---|---|
| 路径中间某段不是目录（该段是普通文件） | `path component is not a directory: <non-dir path> (requested path: <absolute path>)` |
| 上级目录不存在 | `parent directory not found: <first-missing-dir> (requested path: <absolute path>)` |
| 目录存在、文件不存在 | `file not found: <path> (directory exists: <dir>)` |
| 路径是目录 | `path is a directory: <path>` |
| 文件超 16MB | `file is too large (<N> bytes, max 16777216 bytes); use 'grep_search' or shell tools instead` |
| 二进制 / 非法编码 | `file appears to be binary and cannot be read as text` 等 `resource/unsupported_format` |
| 越界访问 | `security error: path "..." is outside of workspace root "..."` |

前三种都返回 `resource/not_found`，以开头短语区分：`path component is not a directory:` 指路径中间那段是普通文件（不是缺目录，也不是缺文件）。
