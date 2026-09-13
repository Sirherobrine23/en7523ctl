package webserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
)

const (
	maxWatchEvents   = 2048
	watchReadChunk   = 8192
	watchPollQuantum = time.Second
)

type mcpOwnerContextKey struct{}

type serialWatchSpec struct {
	ID            string    `json:"id"`
	Port          string    `json:"port"`
	Pattern       string    `json:"pattern"`
	MatchType     string    `json:"match_type"`
	CaseSensitive bool      `json:"case_sensitive"`
	Once          bool      `json:"once"`
	Notify        bool      `json:"notify"`
	Cursor        string    `json:"cursor"`
	CreatedAt     time.Time `json:"created_at"`
}

type serialWatchEvent struct {
	EventID    string    `json:"event_id"`
	WatchID    string    `json:"watch_id"`
	Port       string    `json:"port"`
	Pattern    string    `json:"pattern"`
	MatchType  string    `json:"match_type"`
	Matched    string    `json:"matched"`
	Cursor     string    `json:"cursor"`
	Data       string    `json:"data"`
	DataBase64 string    `json:"data_base64"`
	Timestamp  time.Time `json:"timestamp"`
	Notify     bool      `json:"notify"`

	owner string
}

type serialWatch struct {
	spec   serialWatchSpec
	owner  string
	port   *seriald.ManagedPort
	cancel context.CancelFunc
}

type watchManager struct {
	mu sync.Mutex

	nextWatch uint64
	nextEvent uint64
	watches   map[string]*serialWatch
	events    []serialWatchEvent
	changed   chan struct{}
}

func newWatchManager() *watchManager {
	return &watchManager{
		watches: make(map[string]*serialWatch),
		changed: make(chan struct{}),
	}
}

func mcpOwner(ctx context.Context) string {
	if v, ok := ctx.Value(mcpOwnerContextKey{}).(string); ok && v != "" {
		return v
	}
	return "anonymous"
}

func (m *watchManager) add(parent context.Context, owner string, p *seriald.ManagedPort, portName, pattern, matchType string, caseSensitive, once, notify bool, cursor uint64) (serialWatchSpec, error) {
	if p == nil {
		return serialWatchSpec{}, errors.New("serial watch requires a port")
	}
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return serialWatchSpec{}, errors.New("pattern is required")
	}
	matchType = strings.ToLower(strings.TrimSpace(matchType))
	if matchType == "" {
		matchType = "contains"
	}
	matcher, err := newWatchMatcher(pattern, matchType, caseSensitive)
	if err != nil {
		return serialWatchSpec{}, err
	}

	m.mu.Lock()
	m.nextWatch++
	id := fmt.Sprintf("watch-%d", m.nextWatch)
	ctx, cancel := context.WithCancel(parent)
	spec := serialWatchSpec{
		ID:            id,
		Port:          portName,
		Pattern:       pattern,
		MatchType:     matchType,
		CaseSensitive: caseSensitive,
		Once:          once,
		Notify:        notify,
		Cursor:        strconv.FormatUint(cursor, 10),
		CreatedAt:     time.Now().UTC(),
	}
	watch := &serialWatch{spec: spec, owner: owner, port: p, cancel: cancel}
	m.watches[id] = watch
	m.mu.Unlock()

	go m.run(ctx, watch, cursor, matcher)
	return spec, nil
}

func (m *watchManager) remove(id string) bool {
	m.mu.Lock()
	watch, ok := m.watches[id]
	if ok {
		delete(m.watches, id)
	}
	m.mu.Unlock()
	if ok {
		watch.cancel()
	}
	return ok
}

func (m *watchManager) removeOwned(id, owner string) bool {
	m.mu.Lock()
	watch, ok := m.watches[id]
	if ok && owner != "" && watch.owner != owner {
		ok = false
	}
	if ok {
		delete(m.watches, id)
	}
	m.mu.Unlock()
	if ok {
		watch.cancel()
	}
	return ok
}

func (m *watchManager) complete(id string) {
	m.mu.Lock()
	delete(m.watches, id)
	m.mu.Unlock()
}

func (m *watchManager) list(owner string) []serialWatchSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]serialWatchSpec, 0, len(m.watches))
	for _, watch := range m.watches {
		if owner != "" && watch.owner != owner {
			continue
		}
		out = append(out, watch.spec)
	}
	return out
}

func (m *watchManager) run(ctx context.Context, watch *serialWatch, cursor uint64, matcher *watchMatcher) {
	for {
		chunk, next, truncated, err := watch.port.WaitReadSince(ctx, cursor, watchReadChunk, watchPollQuantum)
		if err != nil {
			return
		}
		if truncated {
			matcher.Reset()
		}
		if len(chunk) == 0 {
			continue
		}
		cursor = next
		matched, ok := matcher.Feed(chunk)
		if !ok {
			continue
		}
		m.publish(serialWatchEvent{
			WatchID:    watch.spec.ID,
			Port:       watch.spec.Port,
			Pattern:    watch.spec.Pattern,
			MatchType:  watch.spec.MatchType,
			Matched:    matched,
			Cursor:     strconv.FormatUint(next, 10),
			Data:       string(chunk),
			DataBase64: base64.StdEncoding.EncodeToString(chunk),
			Timestamp:  time.Now().UTC(),
			Notify:     watch.spec.Notify,
			owner:      watch.owner,
		})
		if watch.spec.Once {
			m.complete(watch.spec.ID)
			return
		}
		matcher.ResetAfterMatch()
	}
}

func (m *watchManager) publish(event serialWatchEvent) {
	m.mu.Lock()
	m.nextEvent++
	event.EventID = strconv.FormatUint(m.nextEvent, 10)
	m.events = append(m.events, event)
	if len(m.events) > maxWatchEvents {
		m.events = append([]serialWatchEvent(nil), m.events[len(m.events)-maxWatchEvents:]...)
	}
	close(m.changed)
	m.changed = make(chan struct{})
	m.mu.Unlock()
}

func (m *watchManager) poll(ctx context.Context, owner, watchID string, after uint64, max int, wait time.Duration, notifyOnly bool) ([]serialWatchEvent, uint64, error) {
	if max <= 0 || max > 128 {
		max = 128
	}
	if wait < 0 {
		wait = 0
	}
	deadline := time.NewTimer(wait)
	if wait == 0 {
		if !deadline.Stop() {
			<-deadline.C
		}
	}
	defer deadline.Stop()

	for {
		m.mu.Lock()
		latest := m.nextEvent
		out := make([]serialWatchEvent, 0)
		for _, event := range m.events {
			id, _ := strconv.ParseUint(event.EventID, 10, 64)
			if id <= after {
				continue
			}
			if owner != "" && event.owner != owner {
				continue
			}
			if watchID != "" && event.WatchID != watchID {
				continue
			}
			if notifyOnly && !event.Notify {
				continue
			}
			event.owner = ""
			out = append(out, event)
			if len(out) >= max {
				break
			}
		}
		changed := m.changed
		m.mu.Unlock()
		if len(out) > 0 || wait == 0 {
			return out, latest, nil
		}
		select {
		case <-ctx.Done():
			return nil, after, context.Cause(ctx)
		case <-deadline.C:
			return nil, latest, nil
		case <-changed:
		}
	}
}

type watchMatcher struct {
	pattern       string
	matchType     string
	caseSensitive bool
	regex         *regexp.Regexp
	buf           []byte
}

func newWatchMatcher(pattern, matchType string, caseSensitive bool) (*watchMatcher, error) {
	m := &watchMatcher{pattern: pattern, matchType: matchType, caseSensitive: caseSensitive}
	switch matchType {
	case "contains", "exact_line":
		return m, nil
	case "regex":
		expr := pattern
		if !caseSensitive {
			expr = "(?i)" + expr
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("invalid watch regex: %w", err)
		}
		m.regex = re
		return m, nil
	default:
		return nil, fmt.Errorf("invalid match_type %q; use contains, exact_line, or regex", matchType)
	}
}

func (m *watchMatcher) Reset() { m.buf = m.buf[:0] }

func (m *watchMatcher) ResetAfterMatch() {
	// Keep no matched material around, otherwise a persistent watch could emit
	// the same match again merely because a later UART chunk arrived.
	m.Reset()
}

func (m *watchMatcher) Feed(chunk []byte) (string, bool) {
	switch m.matchType {
	case "exact_line":
		m.buf = append(m.buf, chunk...)
		for {
			i := bytes.IndexByte(m.buf, '\n')
			if i < 0 {
				if len(m.buf) > 64<<10 {
					m.buf = append([]byte(nil), m.buf[len(m.buf)-(64<<10):]...)
				}
				return "", false
			}
			line := strings.TrimSuffix(string(m.buf[:i]), "\r")
			m.buf = append([]byte(nil), m.buf[i+1:]...)
			if m.equal(line, m.pattern) {
				return line, true
			}
		}
	case "regex":
		m.buf = append(m.buf, chunk...)
		if len(m.buf) > 64<<10 {
			m.buf = append([]byte(nil), m.buf[len(m.buf)-(64<<10):]...)
		}
		loc := m.regex.FindIndex(m.buf)
		if loc == nil {
			return "", false
		}
		return string(m.buf[loc[0]:loc[1]]), true
	default: // contains
		m.buf = append(m.buf, chunk...)
		haystack := m.buf
		needle := []byte(m.pattern)
		if !m.caseSensitive {
			haystack = bytes.ToLower(haystack)
			needle = bytes.ToLower(needle)
		}
		if bytes.Contains(haystack, needle) {
			return m.pattern, true
		}
		keep := len(needle) - 1
		if keep < 0 {
			keep = 0
		}
		if keep > 64<<10 {
			keep = 64 << 10
		}
		if len(m.buf) > keep {
			m.buf = append([]byte(nil), m.buf[len(m.buf)-keep:]...)
		}
		return "", false
	}
}

func (m *watchMatcher) equal(a, b string) bool {
	if m.caseSensitive {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func (s *Server) handleMCPEvents(w http.ResponseWriter, r *http.Request) {
	owner := strings.TrimSpace(r.Header.Get("X-En7523ctl-MCP-Client"))
	if owner == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "X-En7523ctl-MCP-Client is required"})
		return
	}
	if len(owner) > 128 {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "MCP client id is too long"})
		return
	}
	after, err := parseUint64(r.URL.Query().Get("cursor"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid cursor"})
		return
	}
	wait := 25 * time.Second
	if raw := r.URL.Query().Get("wait_ms"); raw != "" {
		ms, parseErr := strconv.Atoi(raw)
		if parseErr != nil || ms < 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid wait_ms"})
			return
		}
		wait = time.Duration(ms) * time.Millisecond
		if wait > s.cfg.MCP.MaxWait.Duration {
			wait = s.cfg.MCP.MaxWait.Duration
		}
	}
	events, next, err := s.watches.poll(r.Context(), owner, "", after, 128, wait, true)
	if err != nil && !errors.Is(err, context.Canceled) {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":      events,
		"next_cursor": strconv.FormatUint(next, 10),
	})
}
