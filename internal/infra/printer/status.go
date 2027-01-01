package printer

import (
	"encoding/json"
	"sync"
)

// statusCache keeps the last full status (1002) and merges pushed deltas
// (6000) into it, as ElegooFdmCC2MessageAdapter::mergeStatusUpdateJson does.
//
// setFull and applyDelta hand the new status to emit while they still hold
// the lock, so statuses are emitted in the order they were applied. emit
// must not block or call back into the cache.
type statusCache struct {
	mu            sync.Mutex
	full          map[string]any // nil until a full status arrives
	lastID        int64          // last 6000 id, -1 if none
	nonContinuous int

	fetches   map[*statusFetch]struct{} // the full statuses on their way
	fetchSeq  int64                     // of the last fetch that began
	appliedBy int64                     // of the latest fetch that was applied
}

// statusFetch is a request for the full status. The printer composes its answer
// some time before it arrives, so a push that arrives first can be newer.
type statusFetch struct {
	seq int64
	// pushed are the deltas that arrived since the request, in order.
	pushed []json.RawMessage
}

// begin notes that a full status is about to be requested. end has to follow.
func (s *statusCache) begin() *statusFetch {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetchSeq++
	f := &statusFetch{seq: s.fetchSeq}
	if s.fetches == nil {
		s.fetches = make(map[*statusFetch]struct{})
	}
	s.fetches[f] = struct{}{}
	return f
}

func (s *statusCache) end(f *statusFetch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.fetches, f)
}

func (s *statusCache) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.full = nil
	s.lastID = -1
	s.nonContinuous = 0
	for f := range s.fetches {
		f.pushed = nil
	}
}

func (s *statusCache) hasFull() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.full != nil
}

// setFull replaces the cache with the full status that f got, and emits it. What
// was pushed since the request stays on top of it: the result may be older, and
// if it is newer, the printer pushes that change as well. A result is dropped
// when that of a later request was applied before it.
func (s *statusCache) setFull(f *statusFetch, raw json.RawMessage, emit func(json.RawMessage)) error {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.seq < s.appliedBy {
		return nil
	}
	for _, p := range f.pushed {
		var delta map[string]any
		if err := json.Unmarshal(p, &delta); err != nil {
			return err
		}
		mergeStatus(m, delta)
	}
	if len(f.pushed) > 0 {
		var err error
		if raw, err = json.Marshal(m); err != nil {
			return err
		}
	}
	s.full, s.appliedBy = m, f.seq
	emit(raw)
	return nil
}

// snapshot returns the merged status as JSON, or nil if none yet.
func (s *statusCache) snapshot() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full == nil {
		return nil
	}
	b, _ := json.Marshal(s.full)
	return b
}

// applyDelta merges one 6000 push and emits the merged status. It returns
// the merged status (nil, and nothing emitted, when there is no full status
// to merge into or the push was dropped) and whether a full refresh should
// be requested.
//
// Sequence check (checkStatusEventContinuity): a push is continuous if its id
// is the previous id + 1, or 0. After 5 non-continuous pushes in a row the
// push is dropped and a full status refresh is requested.
func (s *statusCache) applyDelta(id int64, raw json.RawMessage, emit func(json.RawMessage)) (json.RawMessage, bool) {
	var delta map[string]any
	if err := json.Unmarshal(raw, &delta); err != nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if id >= 0 {
		continuous := s.lastID == -1 || id == s.lastID+1 || id == 0
		s.lastID = id
		if !continuous {
			s.nonContinuous++
			if s.nonContinuous >= 5 {
				s.nonContinuous = 0
				return nil, true
			}
		} else {
			s.nonContinuous = 0
		}
	}
	for f := range s.fetches {
		f.pushed = append(f.pushed, raw)
	}
	if s.full == nil {
		return nil, false
	}
	mergeStatus(s.full, delta)
	b, _ := json.Marshal(s.full)
	emit(b)
	return b, false
}

// mergeStatus deep-merges src into dst. Objects merge recursively; anything
// else (including arrays) overwrites. "exception_code" is always replaced
// whole so cleared exceptions do not linger.
func mergeStatus(dst, src map[string]any) {
	for k, v := range src {
		if k == "exception_code" {
			dst[k] = v
			continue
		}
		sv, sok := v.(map[string]any)
		dv, dok := dst[k].(map[string]any)
		if sok && dok {
			mergeStatus(dv, sv)
			continue
		}
		dst[k] = v
	}
}
