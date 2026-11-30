// Package cache provides in-memory caching for DNS blocking lookups
package cache

import (
	"strings"
	"sync"
	"sync/atomic"

	"github.com/armon/go-radix"
	"github.com/blkhole-sh/blkhole/internal/model"
)

// DomainCache provides fast domain-to-rule lookups using a radix tree
type DomainCache interface {
	Load(domains []*model.Domain, rules []*model.Rule, normalize func(string) (string, bool))
	IsBlocked(domain string, active func(ruleID int) bool) bool
}

// The database enforces UNIQUE(domain_id, allowed); zero denotes no such rule.
type domainRules struct{ allowID, blockID int }

type domainSnapshot struct {
	domainTree   *radix.Tree         // Reversed domain → ID, or []int for colliding legacy rows
	domainToRule map[int]domainRules // Domain ID → allow and block rule IDs
}

// domainCache implements the DomainCache interface
type domainCache struct {
	writeMu  sync.Mutex
	snapshot atomic.Pointer[domainSnapshot]
}

// NewDomainCache creates a new domain cache instance
func NewDomainCache() DomainCache {
	dc := &domainCache{}
	dc.snapshot.Store(newDomainSnapshot())
	return dc
}

func newDomainSnapshot() *domainSnapshot {
	return &domainSnapshot{
		domainTree:   radix.New(),
		domainToRule: make(map[int]domainRules),
	}
}

// Keep the ordinary one-ID entry inline. Only legacy aliases need a shared slice.
func domainIDs(entry any) []int {
	if ids, ok := entry.([]int); ok {
		return ids
	}
	return []int{entry.(int)}
}

func buildDomainTree(domains []*model.Domain, normalize func(string) (string, bool)) *radix.Tree {
	tree := radix.New()
	for _, d := range domains {
		name, ok := normalize(d.Name)
		if !ok {
			continue
		}
		key := reverseDomain(name)
		if previous, exists := tree.Insert(key, d.ID); exists {
			tree.Insert(key, append(domainIDs(previous), d.ID))
		}
	}
	return tree
}

func buildDomainRules(rules []*model.Rule) map[int]domainRules {
	domainToRule := make(map[int]domainRules)
	for _, r := range rules {
		ids := domainToRule[r.DomainID]
		if r.Allowed {
			ids.allowID = r.ID
		} else {
			ids.blockID = r.ID
		}
		domainToRule[r.DomainID] = ids
	}
	return domainToRule
}

func (dc *domainCache) current() *domainSnapshot {
	if snapshot := dc.snapshot.Load(); snapshot != nil {
		return snapshot
	}
	return newDomainSnapshot()
}

// reverseDomain converts "example.com" to "com.example" for radix tree storage
func reverseDomain(domain string) string {
	// Split domain by dots
	parts := strings.Split(domain, ".")

	// Reverse array in-place
	for i := 0; i < len(parts)/2; i++ {
		parts[i], parts[len(parts)-1-i] = parts[len(parts)-1-i], parts[i]
	}

	// Join reversed parts
	return strings.Join(parts, ".")
}

// Load publishes a complete domain cache snapshot.
func (dc *domainCache) Load(domains []*model.Domain, rules []*model.Rule, normalize func(string) (string, bool)) {
	dc.writeMu.Lock()
	defer dc.writeMu.Unlock()

	dc.snapshot.Store(&domainSnapshot{
		domainTree:   buildDomainTree(domains, normalize),
		domainToRule: buildDomainRules(rules),
	})
}

// IsBlocked walks most specific first. Check every ID at a level for active
// exceptions before accepting any block at that level; never match bare TLDs.
func (dc *domainCache) IsBlocked(domain string, active func(ruleID int) bool) bool {
	snapshot := dc.current()
	name := reverseDomain(domain)
	for {
		dot := strings.LastIndexByte(name, '.')
		if dot < 0 {
			return false
		}
		if entry, ok := snapshot.domainTree.Get(name); ok {
			blocked := false
			for _, id := range domainIDs(entry) {
				rules := snapshot.domainToRule[id]
				if rules.allowID != 0 && active(rules.allowID) {
					return false
				}
				blocked = blocked || (rules.blockID != 0 && active(rules.blockID))
			}
			if blocked {
				return true
			}
		}
		name = name[:dot]
	}
}
