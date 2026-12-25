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
