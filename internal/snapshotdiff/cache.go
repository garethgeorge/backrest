package snapshotdiff

import (
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// Cache holds the most recently used Index. Only one: a diff of two large snapshots can be
// hundreds of MB of paths, and the UI browses one pair at a time. It's dropped after ttl without
// use so a long-running server doesn't keep it forever.
type Cache struct {
	ttl   time.Duration
	group singleflight.Group

	mu      sync.Mutex
	key     string
	idx     *Index
	expires time.Time
	timer   *time.Timer
}

func NewCache(ttl time.Duration) *Cache {
	return &Cache{ttl: ttl}
}

// Get returns the Index cached under key, or runs build to create it. Concurrent misses for the
// same key share one build, so a page that requests several directories at once runs the diff once.
func (c *Cache) Get(key string, build func() (*Index, error)) (*Index, error) {
	c.mu.Lock()
	if c.idx != nil && c.key == key {
		c.touchLocked()
		idx := c.idx
		c.mu.Unlock()
		return idx, nil
	}
	c.mu.Unlock()

	v, err, _ := c.group.Do(key, func() (any, error) {
		idx, err := build()
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.key, c.idx = key, idx
		c.touchLocked()
		c.mu.Unlock()
		return idx, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*Index), nil
}

func (c *Cache) touchLocked() {
	c.expires = time.Now().Add(c.ttl)
	if c.timer == nil {
		c.timer = time.AfterFunc(c.ttl, c.expire)
	}
}

func (c *Cache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if remaining := time.Until(c.expires); remaining > 0 {
		c.timer.Reset(remaining)
		return
	}
	c.key, c.idx, c.timer = "", nil, nil
}
