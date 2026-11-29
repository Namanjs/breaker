package mcp

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Namanjs/breaker/internal/flagsmith"
)

type Poller struct {
	gateway  *Gateway
	interval time.Duration

	mu      sync.Mutex
	active  int
	cancel  context.CancelFunc
	closed  bool
	workers sync.WaitGroup

	syncMu   sync.Mutex
	synced   bool
	revision string
}

func NewPoller(gateway *Gateway, interval time.Duration) *Poller {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	return &Poller{gateway: gateway, interval: interval}
}

// Acquire increments the active polling refcount and starts background sync if idle.
func (p *Poller) Acquire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.active++
	if p.active > 1 {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.workers.Add(1)
	go p.poll(ctx)
}

// Release decrements the active polling refcount and stops background sync when idle.
func (p *Poller) Release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == 0 {
		return
	}
	p.active--
	if p.active == 0 && p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
}

func (p *Poller) StartBatch() {
	p.Acquire()
}

func (p *Poller) StopBatch() {
	p.Release()
}

func (p *Poller) Close() {
	p.mu.Lock()
	p.closed = true
	if p.cancel != nil {
		p.cancel()
	}
	p.active = 0
	p.mu.Unlock()
	p.workers.Wait()
}

func (p *Poller) poll(ctx context.Context) {
	defer p.workers.Done()
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.SyncNow(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("Flagsmith sync failed", "error", err)
			}
		}
	}
}

func (p *Poller) SyncNow(ctx context.Context) error {
	p.syncMu.Lock()
	if err := ctx.Err(); err != nil {
		p.syncMu.Unlock()
		return err
	}
	_, doc, err := p.gateway.edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		p.syncMu.Unlock()
		return err
	}
	changes := p.gateway.SyncToolVisibility(doc)
	revision := flagsmith.BaselineRevisionHash(doc)
	updated := !p.synced || p.revision != revision
	p.synced, p.revision = true, revision
	p.syncMu.Unlock()

	if updated || len(changes) > 0 {
		p.gateway.emit(Event{Type: "flagsmith_sync", UpdatedAt: doc.UpdatedAt})
	}
	if len(changes) > 0 {
		p.gateway.emit(Event{Type: "tools_list_changed", UpdatedAt: doc.UpdatedAt, VisibilityChanges: changes})
	}
	return nil
}
