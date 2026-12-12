// Package ui 提供本机单页界面的交付面。
//
// 界面只有一份真源：模块根目录的 web/ 单页与 design-system/tokens.css，
// 二者由根包 assets 用 go:embed 打进二进制；运行期只监听回环地址，不对外开端口
// （桌面窗口形态由内嵌 WebView 加载本机回环页面，见 plan.md）。
package ui

import (
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"time"

	assets "qc-inspection-task-supervision"
)

// Handler 返回本机单页的 HTTP 处理器。
//
// 路由：
//
//	/                          → web/index.html
//	/styles.css、/app.js        → web/ 下的静态资源
//	/design-system/tokens.css  → 设计令牌（design-system/tokens.css 真源）
func Handler() (http.Handler, error) {
	web, err := assets.Web()
	if err != nil {
		return nil, fmt.Errorf("装载界面资源失败：%w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/design-system/tokens.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(assets.TokensCSS())
	})
	mux.Handle("/", staticHandler(web))
	return mux, nil
}

// staticHandler 提供 web/ 下的静态资源。
//
// 只放行 GET / HEAD；其余方法回 405，避免把本地单页变成可写接口。
func staticHandler(web fs.FS) http.Handler {
	files := http.FileServer(http.FS(web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "只读界面资源，不接受写操作", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	})
}

// Listen 在回环地址上监听，返回监听器与实际地址。
//
// addr 传空字符串时由系统分配端口（常驻窗口每次启动的端口都不一样，
// 不会和院内已有服务打架）。
func Listen(addr string) (net.Listener, string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, "", fmt.Errorf("解析监听地址 %q 失败：%w", addr, err)
	}
	if host == "" {
		// 只绑回环：产品形态是本机窗口，不对外开端口。
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, "", fmt.Errorf("监听 %s 失败：%w", addr, err)
	}
	return ln, ln.Addr().String(), nil
}

// NewServer 按给定监听器组装 HTTP 服务。
//
// 默认接内置演示数据源（JSON 接口 + 静态资源）；总集成可改用
// HandlerWithProvider 注入 engine/store 数据源。
func NewServer(ln net.Listener) (*http.Server, error) {
	handler, err := HandlerWithProvider(nil)
	if err != nil {
		return nil, err
	}
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}, nil
}
