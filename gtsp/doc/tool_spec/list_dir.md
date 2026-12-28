# 工具规格：list_dir (目录列表)

## 1. 功能目标
高效探索文件系统结构。它是代理进入新项目、寻找目标文件或验证文件系统状态的“眼睛”。

## 2. 核心功能效果
*   **深度控制 (Recursion & Depth)**：支持递归列出子目录。通过 `depth` 参数限制递归层级，防止在大型项目（如包含 `node_modules`）中产生海量输出。
*   **智能过滤 (Ignore Patterns)**：
    *   **内置忽略**：默认忽略 `.git`, `.DS_Store` 等系统无关文件。
    *   **配置文件支持**：(高级功能) 能够识别并遵循 `.gitignore` 或 `.geminiignore` 中的规则，只显示代理关心的源码文件。
*   **富元数据 (Metadata)**：除了文件名，还应返回文件大小、修改时间以及是否为目录/软链接的信息。
*   **性能优化**：在海量文件目录下，应支持分页返回或结果截断，并告知代理“还有更多文件未列出”。

## 3. 参数定义 (JSON)
*   **`dir_path`** (string): 要列出的目录绝对路径。
*   **`recursive`** (`boolean | null`, 可选): 是否递归列出子目录，默认 `false`。
*   **`depth`** (`integer | null`, 可选): 递归的最大深度，默认 1。
*   **`limit`** (`integer | null`, 可选): 最多返回的条目数，默认 50，上限 200。大于 200 时按 200 处理。响应报 `truncated: true` 时调大。
*   **`ignore_patterns`** (`array of string | null`, 可选): 自定义的忽略规则（Glob 语法）。
*   整数字段接受等值写法（`2.0` / `2e0` / `1.5e1`）：校验前会无损转换为十进制整数字面量再交给 handler；非整数（`2.5`）与超出 Go `int` 范围的值拒绝（`protocol/invalid_params`）。详见 `spec/Protocol.zh.md` §4.2.1。
