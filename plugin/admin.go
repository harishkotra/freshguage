package main

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
)

// The audit surface lives on its own loopback listener rather than in Bifrost's router.
//
// This is a deliberate, source-verified correction to the obvious design: Bifrost mounts
// HTTPTransportPreHook only on the inference route group (server.go wires
// TransportInterceptorMiddleware around RegisterInferenceRoutes), so a plugin cannot claim
// /v1/freshness/* — that path falls through to the UI catch-all. The alternative would be
// patching the host, which defeats the point of shipping a plugin.
//
// Consequence, stated plainly in the README instead of glossed over: these routes do NOT
// inherit Bifrost virtual-key auth, so the listener binds to 127.0.0.1 and refuses anything
// that is not loopback.
func (p *Plugin) startAdmin(addr string) error {
	if addr == "" {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r.RemoteAddr) {
			http.Error(w, "loopback only", http.StatusForbidden)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		res := p.handle(&schemas.HTTPRequest{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  flatten(r.URL.Query()),
			Body:   body,
		})
		if res == nil {
			http.Error(w, "no response", http.StatusInternalServerError)
			return
		}
		for k, v := range res.Headers {
			w.Header().Set(k, v)
		}
		if w.Header().Get("content-type") == "" {
			w.Header().Set("content-type", "application/json")
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(res.Body)
	})

	p.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	p.adminAddr = ln.Addr().String()
	go func() {
		if err := p.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("[freshness] admin listener stopped: %v", err)
		}
	}()
	log.Printf("[freshness] audit surface listening on http://%s", p.adminAddr)
	return nil
}

func (p *Plugin) stopAdmin() {
	if p.srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = p.srv.Shutdown(ctx)
}

func isLoopback(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func flatten(v map[string][]string) map[string]string {
	out := map[string]string{}
	for k, vals := range v {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out
}
