package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"
)

const (
	postPath = "/shutdown_server_initiated"
)

var (
	logger      *slog.Logger
	triggerFile = "/run/killswitch/shutdown_server_initiated"
)

var page = template.Must(template.New("page").Parse(pageHTML))

const pageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Server kill switch</title>
<link rel="icon" href="data:,">
<style>
  html, body { height: 100%; margin: 0; }
  body {
    background: #14161a; color: #9aa0a6;
    display: flex; flex-direction: column;
    align-items: center; justify-content: center; gap: 1.5rem;
    font-family: system-ui, sans-serif;
  }
  #kill {
    width: 220px; height: 220px; border-radius: 50%;
    border: 6px solid #7a0c0c; cursor: pointer;
    background: radial-gradient(circle at 35% 30%, #ff5a5a, #d11a1a 55%, #8f0f0f);
    box-shadow: 0 8px 0 #5c0808, 0 14px 30px rgba(255, 0, 0, .35);
    display: flex; align-items: center; justify-content: center;
    transition: transform .08s, box-shadow .08s;
  }
  #kill:hover { filter: brightness(1.1); }
  #kill:active { transform: translateY(6px); box-shadow: 0 2px 0 #5c0808, 0 6px 14px rgba(255, 0, 0, .35); }
  #kill:disabled { filter: grayscale(.7); cursor: not-allowed; }
  #kill svg { width: 110px; height: 110px; }
  #msg { min-height: 1.5em; }
</style>
</head>
<body>
  <button id="kill" aria-label="Shut down server">
    <svg viewBox="0 0 100 100" fill="none" stroke="#fff" stroke-width="8" stroke-linecap="round">
      <path d="M 67.2 25.4 A 30 30 0 1 1 32.8 25.4"/>
      <path d="M 50 14 L 50 50"/>
    </svg>
  </button>
  <div id="msg"></div>
<script>
  const btn = document.getElementById("kill");
  const msg = document.getElementById("msg");
  btn.addEventListener("click", async () => {
    btn.disabled = true;
    msg.textContent = "Sending...";
    try {
      const res = await fetch({{.PostPath}}, { method: "POST" });
      if (res.ok) {
        msg.textContent = "Shutdown signal sent.";
      } else {
        msg.textContent = "Refused (HTTP " + res.status + ").";
        btn.disabled = false;
      }
    } catch (e) {
      msg.textContent = "Request failed.";
      btn.disabled = false;
    }
  });
</script>
</body>
</html>`

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func client_addr(r *http.Request) (string, string) {
	ip, port, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr, ""
	}
	return ip, port
}

func log_request(level slog.Level, msg string, r *http.Request) {
	ip, port := client_addr(r)
	logger.Log(context.Background(), level, msg,
		"ip", ip, "port", port, "method", r.Method, "url", r.RequestURI)
}

func forbidden(w http.ResponseWriter) {
	http.Error(w, "forbidden", http.StatusForbidden)
}

func handle_get(w http.ResponseWriter, r *http.Request) {
	log_request(slog.LevelInfo, "request", r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := page.Execute(w, struct{ PostPath string }{postPath}); err != nil {
		logger.Error("template execution failed", "err", err)
	}
}

func handle_post(w http.ResponseWriter, r *http.Request) {
	log_request(slog.LevelInfo, "request", r)
	ip, port := client_addr(r)

	// O_EXCL makes "check + create" atomic: no race between concurrent requests.
	f, err := os.OpenFile(triggerFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			logger.Warn("trigger file already exists", "ip", ip, "port", port)
		} else {
			logger.Error("cannot create trigger file", "err", err)
		}
		forbidden(w)
		return
	}

	_, err = fmt.Fprintf(f, "Shutdown requested by %s:%s at %s\n", ip, port, time.Now().Format(time.RFC3339))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(triggerFile)
		logger.Error("cannot write trigger file", "err", err)
		forbidden(w)
		return
	}

	logger.Info("trigger file created", "ip", ip, "port", port)
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, "ok")
}

func main() {
	net_interface := getenv("GO_KILLSWITCH_LISTEN_ADDR", ":8080")
	logPath := getenv("GO_KILLSWITCH_LOG_FILE", "/var/log/api.log")
	triggerFile = getenv("GO_KILLSWITCH_TRIGGER_FILE", triggerFile)

	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot open log file %q: %v\n", logPath, err)
		os.Exit(1)
	}

	logger = slog.New(slog.NewTextHandler(io.MultiWriter(os.Stdout, lf), nil))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", handle_get)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST "+postPath, handle_post)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log_request(slog.LevelError, "rejected request", r)
		forbidden(w)
	})

	srv := &http.Server{
		Addr:              net_interface,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}

	logger.Info("starting", "listen", net_interface, "trigger_file", triggerFile, "log_file", logPath)
	if err := srv.ListenAndServe(); err != nil {
		logger.Error("server stopped", "err", err)
		os.Exit(1)
	}
}
