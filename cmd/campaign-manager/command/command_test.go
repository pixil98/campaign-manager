package command

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// waitFor fails t unless done closes soon.
func waitFor(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("expected: %s; received: nothing after 5s", what)
	}
}

func TestServeStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	server := &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
	started, stopped := make(chan struct{}), make(chan struct{})
	served := make(chan error, 1)
	go func() {
		served <- serve(ctx, server, func(ctx context.Context) {
			close(started)
			<-ctx.Done()
			close(stopped)
		})
	}()
	waitFor(t, started, "the work to start")
	cancel()
	waitFor(t, stopped, "the work to stop")
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("expected: no error; received: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("expected: serve to return; received: nothing after 5s")
	}
}

func TestServeStopsTheWorkWhenTheServerFails(t *testing.T) {
	// An address that can't be listened on.
	server := &http.Server{Addr: "256.0.0.1:1", Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
	stopped := make(chan struct{})
	err := serve(t.Context(), server, func(ctx context.Context) {
		<-ctx.Done()
		close(stopped)
	})
	if err == nil {
		t.Errorf("expected: an error; received: none")
	}
	waitFor(t, stopped, "the work to stop")
}
