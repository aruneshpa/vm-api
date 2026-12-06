// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package stamp

import (
	"sync"
	"time"
)

// DefaultExpectationsTTL bounds how long an unobserved create or delete holds
// back an owner's next batch.
const DefaultExpectationsTTL = 5 * time.Minute

// Expectations remembers, per owner, the machine names it created or deleted
// but has not yet seen in its cache. An owner reconciles new batches only when
// it has none outstanding, so informer lag cannot make it over-create (spec
// 003 FR-23). Keyed by name, so a create that a claim adopts before the
// owner's cache sees it can be cleared by the adoption as well.
type Expectations struct {
	TTL time.Duration
	now func() time.Time

	mu sync.Mutex
	m  map[string]map[string]time.Time // owner key -> name -> deadline
}

// NewExpectations returns an empty set with the default TTL.
func NewExpectations() *Expectations {
	return &Expectations{TTL: DefaultExpectationsTTL, now: time.Now, m: map[string]map[string]time.Time{}}
}

// Expect records names that owner has just created or deleted.
func (e *Expectations) Expect(owner string, names ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.m[owner] == nil {
		e.m[owner] = map[string]time.Time{}
	}
	deadline := e.now().Add(e.TTL)
	for _, n := range names {
		e.m[owner][n] = deadline
	}
}

// Observe clears a name, when its create or delete shows up in the cache.
func (e *Expectations) Observe(owner, name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.m[owner], name)
	if len(e.m[owner]) == 0 {
		delete(e.m, owner)
	}
}

// Pending reports the names still outstanding for owner, dropping expired ones.
func (e *Expectations) Pending(owner string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	out := make([]string, 0, len(e.m[owner]))
	for n, deadline := range e.m[owner] {
		if now.After(deadline) {
			delete(e.m[owner], n)
			continue
		}
		out = append(out, n)
	}
	if len(e.m[owner]) == 0 {
		delete(e.m, owner)
	}
	return out
}

// Forget drops every expectation of owner, when it is deleted.
func (e *Expectations) Forget(owner string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.m, owner)
}
