// Package web 内嵌官网与管理后台。前端源码在 src/，构建产物输出到 static/。
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:static
var embedded embed.FS

// Handler 提供静态文件；未知路径返回 index.html，由前端路由处理。
func Handler(supabaseURL string) http.Handler {
	files, _ := fs.Sub(embedded, "static")
	server := http.FileServerFS(files)
	index, err := fs.ReadFile(files, "index.html")
	csp := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' " + supabaseURL +
		"; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer") // 邀请链接带有一次性凭证
		h.Set("Content-Security-Policy", csp)
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if f, ferr := fs.Stat(files, name); ferr == nil && !f.IsDir() && name != "index.html" {
			if strings.HasPrefix(name, "assets/") { // 文件名带内容哈希
				h.Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			server.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "官网未构建：请先在 ai-gateway/web 执行 npm ci && npm run build，再编译网关", http.StatusNotFound)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK) // gin 的 NoRoute 默认是 404
		w.Write(index)
	})
}
