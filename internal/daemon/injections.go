// injections.go remembers what each session has already been given, so the
// same memories and workstream summary are not re-sent on every prompt. The
// agent still holds them in its context window. The history is in memory
// only: losing it on a daemon restart costs one repeat.
package daemon

import (
	"database/sql"
	"sync"

	"mom/internal/retrieval"
)

const (
	// repeatAfterPrompts re-sends an item after this many prompts, for
	// harnesses that compact a conversation without telling mom.
	repeatAfterPrompts = 20
	// maxTrackedSessions bounds memory use in a long-running daemon.
	maxTrackedSessions = 1000
	// workstreamItem is the history key for the workstream summary; memory
	// ids never take this form.
	workstreamItem = "workstream"
)

// sessionKey includes the database so that separate databases served by one
// process never share history.
type sessionKey struct {
	db      *sql.DB
	session string
}

type injectedItem struct {
	fingerprint string
	prompt      int
}

type sessionHistory struct {
	prompts int
	items   map[string]injectedItem
}

type injectionLedger struct {
	mu       sync.Mutex
	sessions map[sessionKey]*sessionHistory
}

var injections = &injectionLedger{sessions: map[sessionKey]*sessionHistory{}}

// unseen starts a new prompt for key and returns the memories and workstream
// block the session does not already hold. A request without a session gets
// everything.
func (l *injectionLedger) unseen(key sessionKey, ranked []retrieval.RankedResult, workstreamBlock string) ([]retrieval.RankedResult, string) {
	if key.session == "" {
		return ranked, workstreamBlock
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	history := l.history(key)
	history.prompts++

	fresh := make([]retrieval.RankedResult, 0, len(ranked))
	for _, result := range ranked {
		if history.isNew(result.Memory.ID, memoryFingerprint(result)) {
			fresh = append(fresh, result)
		}
	}
	if !history.isNew(workstreamItem, workstreamBlock) {
		workstreamBlock = ""
	}
	return fresh, workstreamBlock
}

// record notes what was actually rendered for key.
func (l *injectionLedger) record(key sessionKey, rendered []retrieval.RankedResult, workstreamBlock string) {
	if key.session == "" {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	history := l.history(key)
	for _, result := range rendered {
		history.items[result.Memory.ID] = injectedItem{memoryFingerprint(result), history.prompts}
	}
	if workstreamBlock != "" {
		history.items[workstreamItem] = injectedItem{workstreamBlock, history.prompts}
	}
}

// forget drops key's history, for when the agent's context was reset.
func (l *injectionLedger) forget(key sessionKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.sessions, key)
}

// history must be called with l.mu held.
func (l *injectionLedger) history(key sessionKey) *sessionHistory {
	if history, ok := l.sessions[key]; ok {
		return history
	}
	if len(l.sessions) >= maxTrackedSessions {
		clear(l.sessions)
	}
	history := &sessionHistory{items: map[string]injectedItem{}}
	l.sessions[key] = history
	return history
}

func (h *sessionHistory) isNew(id, fingerprint string) bool {
	item, ok := h.items[id]
	if !ok || item.fingerprint != fingerprint {
		return true
	}
	return h.prompts-item.prompt >= repeatAfterPrompts
}

// memoryFingerprint changes whenever the text a session was shown changes.
func memoryFingerprint(result retrieval.RankedResult) string {
	return result.Memory.Title + "\x00" + result.Memory.Summary
}
