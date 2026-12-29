# PrinterConsole 协作与发布规范

## 发布流程（必须遵守）

1. **编写面向用户的中文发布说明**：
   - 在打版本标签（`vX.Y.Z`）之前，**必须**在 `docs/releases/vX.Y.Z.md` 创建对应的发布说明文件（参考 `docs/releases/v0.2.12.md`）。
   - 发布说明必须使用**面向最终用户的简体中文**，按 `### ✨ 新功能`、`### 🐛 问题修复`、`### ⚡ 性能优化` 等分组编写，说明“用户能感受到的变化与用途”，避免直接暴露内部文件/函数名或英文 Commit 标题。
   - `.github/workflows/release.yml` 会优先读取 `docs/releases/${GITHUB_REF_NAME}.md` 作为 GitHub Release 与应用内「软件更新」展示的发布说明；若缺失该文件，才会退回 `git-cliff` 从提交记录生成。

2. **发布前验证**：
   - 前端修改需在 `web/` 下通过 `npm run build` 与 `npm test`。
   - Go 代码修改需通过 `go test ./...`。

3. **提交与打 Tag**：
   - 先将代码与 `docs/releases/vX.Y.Z.md` 一并提交并推送到 `master`。
   - 确认远端同步后再创建并推送 `vX.Y.Z` 标签触发 GitHub Release 构建。

## 前端 UI 与按钮规范（必须遵守）

1. **按钮体系与视觉 Token（单一来源）**：
   - 全站按钮统一使用 Naive UI `<NButton>`，主题变量集中维护在 `web/src/styles/naive-theme.ts`（并与 `web/src/styles/theme.css` 的颜色/字号/圆角 Token 对齐），禁止在组件里新增手写 `.pc-btn` / `.xxx-btn` / `.hdr-pill` / 硬编码色值（如 `#336fea`）。
   - **尺寸仅 3 档**：`tiny` (`24px`，表格/面板内)、`small` (`28px`，工具栏/卡片头)、`medium` (`34px`，弹窗底栏/顶栏主 CTA)。
   - **圆角与可点性边界**：可点击按钮一律矩形圆角（`5px` / `6px`）；`999px` 全圆角胶囊（`.pc-status-pill`）**仅用于不可点击的只读状态标签**。
   - **语义色分工**：主操作与激活态（`aria-pressed="true"` / `.pc-seg-btn`）统一使用蓝色 `--pc-primary`；绿色 `--pc-green` 仅表示“在线/运行/控制中”等状态；禁止将 `--pc-accent` 与 `#fff` 硬编码配对（深色模式会白底白字）。
   - **弹窗底栏**：所有 `<NModal>` / 弹窗页脚统一使用 `<NButton>`（默认 `medium`），不得复用 `22px` 迷你工具按钮。

2. **信息架构与交互位置**：
   - **一个功能一个主入口**：
     - 「局域网发现」仅保留顶栏入口（侧栏 ZeroConf 为只读状态卡）。
     - 「设备分组」筛选仅保留侧栏入口，不在总览/设备列表筛选栏重复放分组下拉框。
     - 「急停 (M112)」仅保留在单设备控制页顶栏最右侧独立隔离区，右侧 G-code 面板不得重复放置。
     - 「外观主题切换」放在侧栏底部，不占用全局顶栏。
   - **面板单源切换**：右侧调试面板（`G-code` / `SSH 终端` / `摄像头`）默认 `showModeTabs: false`，统一由 `ControlView` 顶栏切换，且头部高度统一 `38px`、命名一致。
   - **上下文批量操作**：列表与总览页未勾选设备时隐藏批量按钮（不常驻 `(0)` 灰钮）；勾选 1+ 台后统一复用 `DeviceBatchBar.vue` 与 `BatchRenameModal.vue`。
   - **卡片头稳定性**：`PrinterCard` 头部操作固定为「控制」+「更多操作」，不随 `2/3/4` 列密度增减或隐藏。
   - **安全策略**：双击卡片预览画面进入单设备页保持「只读观察」（`requestControl: false`）；点击明确的「控制」按钮才自动申请控制权。
