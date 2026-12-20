package app

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
)

//go:embed web
var webFiles embed.FS

// Handler serves the control panel and its JSON API.
//
// The page is meant for the laptop it runs on. To keep other web sites open in
// the same browser from driving it, every request must name this machine in
// Host (no DNS rebinding), and changes must be JSON posts from this page's origin.
func Handler(s *Service, listenAddr string) http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFiles, "web")
	mux.Handle("GET /", http.FileServerFS(static))

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, s.Status())
	})
	mux.HandleFunc("GET /api/snapshot", func(w http.ResponseWriter, r *http.Request) {
		b := s.Snapshot()
		if b == nil {
			b = []byte("null")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, publicConfig(s.Config()))
	})
	mux.HandleFunc("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		var c Config
		if !readJSON(w, r, &c) {
			return
		}
		if err := s.SetConfig(c); err != nil {
			writeError(w, 400, err)
			return
		}
		writeJSON(w, 200, publicConfig(s.Config()))
	})
	mux.HandleFunc("POST /api/test", func(w http.ResponseWriter, r *http.Request) {
		var c Config
		if !readJSON(w, r, &c) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		writeJSON(w, 200, s.Test(ctx, c))
	})
	mux.HandleFunc("POST /api/start", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Start(); err != nil {
			writeError(w, 400, err)
			return
		}
		writeJSON(w, 200, s.Status())
	})
	mux.HandleFunc("POST /api/stop", func(w http.ResponseWriter, r *http.Request) {
		s.Stop()
		writeJSON(w, 200, s.Status())
	})
	mux.HandleFunc("POST /api/rebind", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Rebind(); err != nil {
			writeError(w, 400, err)
			return
		}
		writeJSON(w, 200, s.Status())
	})
	return guard(mux, listenAddr)
}

// publicConfig never sends the token back to the page.
func publicConfig(c Config) map[string]any {
	return map[string]any{
		"fpvt_url":         c.FPVTURL,
		"server":           c.Server,
		"event":            c.Event,
		"has_token":        c.Token != "",
		"interval_seconds": c.IntervalSeconds,
		"publish_names":    c.PublishNames,
		"consecutive_laps": c.ConsecutiveLaps,
		"enabled":          c.Enabled,
	}
}

func guard(next http.Handler, listenAddr string) http.Handler {
	_, port, _ := net.SplitHostPort(listenAddr)
	loopbackOnly := isLoopbackListen(listenAddr)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loopbackOnly && !isLocalHost(r.Host, port) {
			http.Error(w, "use http://localhost:"+port+"/", http.StatusMisdirectedRequest)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
				writeError(w, 403, errString("cross-site request refused"))
				return
			}
			ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if ct != "application/json" {
				writeError(w, 415, errString("send JSON"))
				return
			}
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return true
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isLocalHost(hostHeader, port string) bool {
	host, p, err := net.SplitHostPort(hostHeader)
	if err != nil {
		host, p = hostHeader, ""
	}
	if p != "" && p != port {
		return false
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type errString string

func (e errString) Error() string { return string(e) }

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := dec.Decode(v); err != nil {
		writeError(w, 400, errString("bad JSON: "+err.Error()))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
