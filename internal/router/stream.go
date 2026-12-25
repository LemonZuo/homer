package router

import (
	"context"
	"net/http"
	"strings"
)

// CancelStreamsOn 让 SSE 长连接（路径以 /stream 结尾）随 stop 结束。
// http.Server.Shutdown 会等所有请求返回，而 SSE 不会自己结束，不主动取消就必然等到超时；
// 普通请求不受影响，照常收尾。
func CancelStreamsOn(stop context.Context, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			detach := context.AfterFunc(stop, cancel)
			defer detach()
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}
