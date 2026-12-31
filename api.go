package main

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

func equalSecret(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func equalBearer(header, token string) bool {
	if token == "" {
		return false
	}
	got, ok := strings.CutPrefix(header, "Bearer ")
	return ok && equalSecret(got, token)
}

type request struct {
	Action string        `json:"action"`
	Device string        `json:"device"`
	User   string        `json:"user"`
	Check  string        `json:"check"`
	Stream streamOptions `json:"stream,omitempty"`
}

func handler(g *gateway, host, owner, agent string, files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		if r.Host != host || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+host) {
			http.Error(w, "仅限本机访问", 403)
			return
		}
		if r.URL.Path != "/api" {
			files.ServeHTTP(w, r)
			return
		}
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "请求格式错误", 400)
			return
		}
		key := r.Header.Get("Authorization")
		isAgent := equalBearer(key, agent)
		if !isAgent && !equalBearer(key, owner) {
			http.Error(w, "请使用启动时显示的完整链接打开管理台。", 401)
			return
		}
		var req request
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "无效参数", 400)
			return
		}
		if isAgent && req.Action != "refresh" && req.Action != "run" && !(g.autoAgent && req.Action == "grant") {
			http.Error(w, "Agent 无权操作", 403)
			return
		}
		ctx := r.Context()
		var result any
		var err error
		switch req.Action {
		case "desktop-pair", "desktop-start":
			if err = g.refresh(ctx); err == nil {
				err = g.startDesktop(ctx, req.Device, req.Action, req.Stream)
			}
		case "desktop-stop":
			err = g.stopDesktop(req.Device)
		case "state":
		case "refresh":
			if g.refresh(ctx) == nil && !isAgent {
				g.measure()
			}
		case "run":
			actor := "控制台"
			if isAgent {
				actor = "Agent"
			}
			result, err = g.run(ctx, req.Device, req.Check, actor)
		case "grant", "grant-exec", "grant-readonly":
			if err = g.refresh(ctx); err == nil {
				err = g.modeFor(req.Device, req.Action, strings.TrimSpace(req.User), isAgent)
			}
		default:
			err = g.mode(req.Device, req.Action, "")
		}
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		if result == nil {
			result = g.snapshot(isAgent)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	})
}
