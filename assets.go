// Package assets 把界面静态资源打进二进制。
//
// 界面资源只有一份真源：模块根目录下的 web/ 单页与 design-system/tokens.css 令牌文件。
// go:embed 只能嵌入「所在包目录及其子目录」里的文件，所以承载 embed 的包必须放在
// 模块根目录；业务侧通过 internal/ui 使用它，不直接依赖本包。
package assets

import (
	"embed"
	"io/fs"
)

//go:embed web
var webFS embed.FS

//go:embed design-system/tokens.css
var tokensCSS []byte

// Web 返回单页资源文件系统（根为 web/ 目录内容，首页 index.html）。
func Web() (fs.FS, error) {
	return fs.Sub(webFS, "web")
}

// TokensCSS 返回设计令牌文件内容（design-system/tokens.css）。
//
// 令牌与 web/ 下的样式是同一份真源，运行期直接吐给浏览器，
// 不在 Go 侧再复制一份，避免两处漂移。
func TokensCSS() []byte {
	return tokensCSS
}
