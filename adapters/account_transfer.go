package adapters

// 账号批量导入/导出（可选接口）：宿主可以用同一套 API 迁移账号。
// 记录格式与 DSH 的账号转移文件一致（JSON 数组，含 access_token / refresh_token /
// uid / nickname / domain / expiresAt / auth_raw ...），便于不同软件/插件之间互通。
type AccountExporter interface {
	// ExportAccounts 返回指定账号（id 形如 "trae-0"，也接受 userId/账号名）的转移记录。
	ExportAccounts(ids []string) ([]map[string]any, error)
}

type AccountImporter interface {
	// ImportAccounts 接收转移文件内容（JSON 数组、{accounts:[...]} 或 {text:"<数组>"}），
	// 返回 imported/skipped 等计数；格式错误返回 error。
	ImportAccounts(data []byte) (map[string]any, error)
}
