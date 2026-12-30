package config

import "testing"

// Whoever read the configuration before a change keeps what they read.
func TestUpdateChangesCopy(t *testing.T) {
	old := Get()
	t.Cleanup(func() { lock.Lock(); config = old; lock.Unlock() })
	before := old.TraktToken

	Update(func(c *Configuration) { c.TraktToken = "new" })
	if old.TraktToken != before || Get().TraktToken != "new" {
		t.Errorf("read before %q, now %q", old.TraktToken, Get().TraktToken)
	}
}
