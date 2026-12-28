# 工具规格：edit (精细化编辑)

## 1. 功能目标
通过“寻找并替换”的方式对文件进行局部修改，避免全量重写大文件。旨在提高修改效率、节省 Token 消耗，并防止因模型截断导致的文件内容损坏。

## 2. 核心功能效果
*   **精确匹配替换**：要求代理提供一段在文件中**唯一存在**的旧字符串（`old_string`），并将其替换为新字符串（`new_string`）。
*   **安全性校验**：
    *   如果 `old_string` 在文件中不存在，工具报错并提示“未找到匹配项”。
    *   如果 `old_string` 在文件中存在多处且未指定 `allow_multiple`，工具报错并提示“匹配项不唯一”，要求代理提供更多上下文。
*   **原子性与一致性**：最大支持 **16MB** 文本文件；严格按声明编码（默认 `utf-8`）无损解码、编辑并严格重编码写回，保持文件原有的缩进、BOM 与换行符格式（CRLF/LF；若文件使用 CRLF，请在 `old_string`/`new_string` 中一并包含 `\r\n`）。
*   **结果反馈**：核心结果仍是 `file_path` / `status` / `message`。执行成功后，标准 unified diff 放在扩展字段 `__extend` 中（默认开启，无开关、无 per-call 参数）；面向 LLM 的客户端（pytspclient）会把它从模型可见结果里摘出，由调用方按需读取，前端用它渲染改动。完整字段与限制见 `spec/tools/edit.md`。

## 3. 参数定义 (JSON)
*   `file_path` (string): 文件的绝对路径。
*   `old_string` (string): 待替换的原始文本块（必须精确匹配）。
*   `new_string` (string): 替换后的目标文本。
*   `allow_multiple` (`boolean | null`, 可选): 是否允许替换所有匹配项，默认为 `false`。
*   `instruction` (`string | null`, 可选): 描述此次修改的意图，用于日志记录。
*   `encoding` (`string | null`, 可选): 文件编码格式，默认 `utf-8`。支持 `utf-8` (`utf8`)、`utf-16le`、`utf-16be`、`gbk` (`gb2312`)、`gb18030`、`windows-1252` (`cp1252`)、`iso-8859-1` (`latin1`)；不接受裸 `utf-16`。
