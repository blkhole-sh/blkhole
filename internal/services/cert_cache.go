package services

import (
	"container/list"
	"crypto/tls"
	"sync"
	"time"
)

type leafCacheEntry struct {
	host     string
	cert     *tls.Certificate
	notAfter time.Time
}

// leafCertCache is a bounded, concurrency-safe LRU cache for signed leaf
// certificates that automatically drops entries approaching expiry.
type leafCertCache struct {
	maxEntries  int
	renewBefore time.Duration

	mu      sync.Mutex
	lru     *list.List
	entries map[string]*list.Element
}

func newLeafCertCache(maxEntries int, renewBefore time.Duration) *leafCertCache {
	return &leafCertCache{
		maxEntries:  maxEntries,
		renewBefore: renewBefore,
		lru:         list.New(),
		entries:     make(map[string]*list.Element, maxEntries),
	}
}

// getOrCreate returns a valid cached certificate for host or calls create to
// mint and store a fresh one.
func (c *leafCertCache) getOrCreate(
	host string,
	now time.Time,
	create func() (*tls.Certificate, time.Time, error),
) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if cert, ok := c.getLocked(host, now); ok {
		return cert, nil
	}

	cert, notAfter, err := create()
	if err != nil {
		return nil, err
	}

	c.putLocked(host, cert, notAfter)
	return cert, nil
}

// getLocked looks up host and promotes it to the front of the LRU list.
// Entries not yet valid (e.g. after a clock step back) or inside the renewal
// window are removed so the caller re-signs them.
func (c *leafCertCache) getLocked(host string, now time.Time) (*tls.Certificate, bool) {
	elem, ok := c.entries[host]
	if !ok {
		return nil, false
	}

	entry := elem.Value.(*leafCacheEntry)
	notYetValid := entry.cert.Leaf != nil && now.Before(entry.cert.Leaf.NotBefore)
	if notYetValid || !now.Add(c.renewBefore).Before(entry.notAfter) {
		c.lru.Remove(elem)
		delete(c.entries, host)
		return nil, false
	}

	c.lru.MoveToFront(elem)
	return entry.cert, true
}

// putLocked inserts a new certificate at the front and evicts the least
// recently used entry when capacity is reached.
func (c *leafCertCache) putLocked(host string, cert *tls.Certificate, notAfter time.Time) {
	if c.lru.Len() >= c.maxEntries {
		if oldest := c.lru.Back(); oldest != nil {
			evicted := oldest.Value.(*leafCacheEntry)
			delete(c.entries, evicted.host)
			c.lru.Remove(oldest)
		}
	}

	elem := c.lru.PushFront(&leafCacheEntry{
		host:     host,
		cert:     cert,
		notAfter: notAfter,
	})
	c.entries[host] = elem
}
