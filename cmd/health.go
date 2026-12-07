package cmd

import (
	"context"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

// workerHealthServer exposes lightweight /healthz and /readyz HTTP endpoints for
// background daemons (prober, scheduler, alerter, heartbeater) so Kubernetes
// readiness/liveness probes work without delaying startups or dropping traffic.
type workerHealthServer struct {
	ready atomic.Bool
	srv   *http.Server
}

func startWorkerHealthServer(ctx context.Context, l *logrus.Logger, checkReady func(context.Context) error) *workerHealthServer {
	port := os.Getenv("HEALTH_PORT")
	if port == "" {
		port = "8081"
	}

	h := &workerHealthServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if !h.ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("not ready"))
			return
		}
		if checkReady != nil {
			checkCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := checkReady(checkCtx); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(err.Error()))
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready"))
	})

	h.srv = &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		l.WithField("addr", h.srv.Addr).Info("Starting daemon health server")
		if err := h.srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			l.WithError(err).Warn("Daemon health server exited")
		}
	}()

	go func() {
		<-ctx.Done()
		h.SetReady(false)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = h.srv.Shutdown(shutdownCtx)
	}()

	return h
}

func (h *workerHealthServer) SetReady(v bool) {
	if h == nil {
		return
	}
	h.ready.Store(v)
}
