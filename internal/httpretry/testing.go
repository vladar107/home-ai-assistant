package httpretry

import "sync/atomic"

var skipWaits atomic.Bool

func WithoutWaits(t interface{ Cleanup(func()) }) {
	skipWaits.Store(true)
	t.Cleanup(func() { skipWaits.Store(false) })
}
