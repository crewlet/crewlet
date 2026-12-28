package engine

import (
	"sync"

	"github.com/crewlet/crewlet/internal/email/mailserver"
)

// emailPort is this node's way to other mail servers.
type emailPort struct {
	mu        sync.Mutex
	processes *mailserver.Server // made at the first use
	closed    bool
}

// emailProcesses is what opens emails on this node and speaks with other mail servers, each time
// in a process of its own (internal/email/mailserver). There is one, which [Engine.stopEmail]
// closes.
func (e *Engine) emailProcesses() *mailserver.Server {
	p := &e.email.port
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.processes == nil {
		p.processes = mailserver.New(mailserver.Options{Metrics: e.metrics})
		if p.closed {
			_ = p.processes.Close()
		}
	}
	return p.processes
}

// closeEmailProcesses ends them, and has whoever asks later find none.
func (e *Engine) closeEmailProcesses() {
	p := &e.email.port
	p.mu.Lock()
	processes := p.processes
	p.closed = true
	p.mu.Unlock()
	if processes != nil {
		_ = processes.Close()
	}
}
