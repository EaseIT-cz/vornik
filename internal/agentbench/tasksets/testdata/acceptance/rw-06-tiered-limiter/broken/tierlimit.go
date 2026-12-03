package tierlimit

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	ErrUnknownTier = errors.New("tierlimit: unknown tier")
	ErrUnknownKey  = errors.New("tierlimit: unknown key")
)

type Tier struct {
	Name            string
	Capacity        int
	RefillPerSecond float64
}

type bucket struct {
	tier            Tier
	tokens          float64
	at              time.Time
	allowed, denied int
}

type Limiter struct {
	mu    sync.Mutex
	now   func() time.Time
	tiers map[string]Tier
	keys  map[string]*bucket
}

func New(tiers []Tier, now func() time.Time) (*Limiter, error) {
	l := &Limiter{now: now, tiers: map[string]Tier{}, keys: map[string]*bucket{}}
	for _, t := range tiers {
		switch {
		case t.Name == "":
			return nil, errors.New("tierlimit: a tier needs a name")
		case t.Capacity <= 0:
			return nil, fmt.Errorf("tierlimit: tier %q needs a positive capacity", t.Name)
		case t.RefillPerSecond < 0:
			return nil, fmt.Errorf("tierlimit: tier %q refills at a negative rate", t.Name)
		}
		if _, dup := l.tiers[t.Name]; dup {
			return nil, fmt.Errorf("tierlimit: tier %q is defined twice", t.Name)
		}
		l.tiers[t.Name] = t
	}
	return l, nil
}

func (b *bucket) refill(now time.Time) {
	// broken: whole tokens only, and the clock moves on, so the fraction is lost
	b.tokens = min(b.tokens+float64(int(now.Sub(b.at).Seconds()*b.tier.RefillPerSecond)), float64(b.tier.Capacity))
	b.at = now
}

func (l *Limiter) Assign(key, tier string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.tiers[tier]
	if !ok {
		return ErrUnknownTier
	}
	now := l.now()
	if b, ok := l.keys[key]; ok {
		b.refill(now)
		b.tier = t
		b.tokens = min(b.tokens, float64(t.Capacity))
		return nil
	}
	l.keys[key] = &bucket{tier: t, tokens: float64(t.Capacity), at: now}
	return nil
}

func (l *Limiter) Allow(key string, cost int) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if cost <= 0 {
		return false, fmt.Errorf("tierlimit: cost %d must be positive", cost)
	}
	b, ok := l.keys[key]
	if !ok {
		return false, ErrUnknownKey
	}
	b.refill(l.now())
	if b.tokens < float64(cost) {
		b.denied++
		return false, nil
	}
	b.tokens -= float64(cost)
	b.allowed++
	return true, nil
}

func (l *Limiter) Refund(key string, n int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.keys[key]
	if !ok {
		return ErrUnknownKey
	}
	b.refill(l.now())
	b.tokens = min(b.tokens+float64(n), float64(b.tier.Capacity))
	return nil
}

func (l *Limiter) Stats(key string) (int, int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.keys[key]
	if !ok {
		return 0, 0, ErrUnknownKey
	}
	return b.allowed, b.denied, nil
}
