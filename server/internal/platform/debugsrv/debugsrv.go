// Package debugsrv serves Go's pprof handlers on a listener of its own (CI-O-007, docs/conventions.md §8): the API
// server and the worker start it when YT_DEBUG_ADDR is set, which config.Load allows only with YT_ENV dev or ci. It is
// never mounted on the API engine, so no Nginx route reaches it; bind it to 127.0.0.1 (or the compose network) only.
package debugsrv

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof" //nolint:gosec // G108: pprof is wanted here; it is served on its own mux and listener (YT_DEBUG_ADDR, dev and ci only), never on the API engine or http.DefaultServeMux
	"time"
)

// Timeouts of the listener. WriteTimeout must outlast the longest profile asked for: net/http/pprof refuses a
// ?seconds= at or above it, and the default CPU profile takes 30 s.
const (
	ReadHeaderTimeout = 5 * time.Second
	ReadTimeout       = 10 * time.Second
	WriteTimeout      = 2 * time.Minute
	IdleTimeout       = time.Minute
)

// Server is a running pprof listener.
type Server struct {
	srv *http.Server
	ln  net.Listener
}

// Handler returns the pprof routes under /debug/pprof/ on a mux of their own.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index) // also the named profiles: heap, goroutine, allocs, block, mutex, threadcreate
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

// Start listens on addr and serves Handler until Close. An empty addr returns (nil, nil): pprof is off. The listen
// error (address in use, bad address) is returned at once, so the process does not start half-configured.
func Start(addr string, log *slog.Logger) (*Server, error) {
	if addr == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, srv: &http.Server{
		Handler:           Handler(),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
	}}
	go func() {
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("pprof listener stopped", "err", err.Error())
		}
	}()
	log.Warn("pprof listening (YT_DEBUG_ADDR; dev and ci only)", "addr", ln.Addr().String())
	return s, nil
}

// Addr is the address the listener is bound to (with the real port when addr asked for :0).
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Close stops the listener and closes every open connection at once, so a profile or trace still running (for up to
// WriteTimeout) is cut off and never holds up the process's shutdown. Safe on a nil *Server.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	return s.srv.Close()
}
