//go:build !linux || race

package pdftext

// macOS does not enforce memory limits, and the race detector's shadow memory would trip Linux's,
// so the watchdog is the memory bound here.
func limitMemory(uint64) error {
	return nil
}
