package factory

// Admits reports whether the in-flight set may take the item: the run's
// total, where declared, against the items in flight, and the limit on each
// tag the item carries, against the items in flight that carry it. The item
// counts against every tag it carries and against the total. Where the run
// declares no limits, every item is admitted: the limits are the
// factory's own to declare, never its to invent.
func Admits(c *Concurrency, inflight []Item, item Item) bool {
	if c == nil {
		return true
	}
	if c.Total != nil && len(inflight) >= *c.Total {
		return false
	}
	for _, tag := range item.Tags {
		if limit, ok := c.Tags[tag]; ok && countCarrying(inflight, tag) >= limit {
			return false
		}
	}
	return true
}

// countCarrying counts the items in flight that carry the tag.
func countCarrying(items []Item, tag string) int {
	n := 0
	for _, item := range items {
		for _, carried := range item.Tags {
			if carried == tag {
				n++
				break
			}
		}
	}
	return n
}
