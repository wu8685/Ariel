package desktopagent

import "sync/atomic"

// BrainTurns counts brain turns that have started and not yet completed.
// The Desktop supervisor uses it to avoid cancelling a session mid-turn.
type BrainTurns struct{ n atomic.Int32 }

func (b *BrainTurns) Begin() {
	if b != nil {
		b.n.Add(1)
	}
}

func (b *BrainTurns) End() {
	if b == nil {
		return
	}
	for {
		current := b.n.Load()
		if current <= 0 {
			return
		}
		if b.n.CompareAndSwap(current, current-1) {
			return
		}
	}
}

func (b *BrainTurns) Busy() bool {
	return b != nil && b.n.Load() > 0
}
