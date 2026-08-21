package routing

import (
	"fmt"
	"math"
	"sync"
	"time"

	"marketpaket/internal/domain"
)

// cacheBucket is the departure-time granularity. Travel time does not change
// meaningfully within a quarter hour, so this collapses a large share of lookups.
const cacheBucket = 15 * time.Minute

// coordScale quantises coordinates to 3 decimal places, roughly 110m of
// latitude and 85m of longitude at Bursa's latitude. Two pickups from the same
// apartment block therefore share a cache entry.
const coordScale = 1000

type cacheKey struct {
	aLat, aLng int32
	bLat, bLng int32
	bucket     int64
}

// Cache memoises another provider. It matters most for a network-backed
// provider, where an uncached matrix lookup costs hundreds of milliseconds and
// the optimizer performs many per decision.
type Cache struct {
	inner Provider

	mu      sync.RWMutex
	entries map[cacheKey]Leg
	hits    int64
	misses  int64
}

func NewCache(inner Provider) *Cache {
	return &Cache{inner: inner, entries: make(map[cacheKey]Leg)}
}

func quant(v float64) int32 { return int32(math.Round(v * coordScale)) }

func (c *Cache) Route(from, to domain.Point, depart time.Time) (Leg, error) {
	k := cacheKey{
		aLat:   quant(from.Lat),
		aLng:   quant(from.Lng),
		bLat:   quant(to.Lat),
		bLng:   quant(to.Lng),
		bucket: depart.Unix() / int64(cacheBucket.Seconds()),
	}

	c.mu.RLock()
	leg, ok := c.entries[k]
	c.mu.RUnlock()
	if ok {
		c.mu.Lock()
		c.hits++
		c.mu.Unlock()
		return leg, nil
	}

	leg, err := c.inner.Route(from, to, depart)
	if err != nil {
		return Leg{}, err
	}
	c.mu.Lock()
	c.entries[k] = leg
	c.misses++
	c.mu.Unlock()
	return leg, nil
}

func (c *Cache) Name() string { return "cached:" + c.inner.Name() }

// Stats returns hits, misses and hit rate.
func (c *Cache) Stats() (hits, misses int64, rate float64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	total := c.hits + c.misses
	if total == 0 {
		return 0, 0, 0
	}
	return c.hits, c.misses, float64(c.hits) / float64(total)
}

func (c *Cache) String() string {
	h, m, r := c.Stats()
	return fmt.Sprintf("route cache: %d hits / %d misses (%.1f%% hit rate, %d entries)",
		h, m, r*100, len(c.entries))
}
