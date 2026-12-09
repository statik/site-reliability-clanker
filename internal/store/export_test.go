package store

import (
	"context"
	"slices"
	"time"
)

// WriterLock is the key of the writer lock.
const WriterLock = writerLock

// TCPUserTimeout is the longest time that a session of the lock stays after its peer
// stopped.
const TCPUserTimeout = tcpUserTimeout

// SessionSettings returns the settings that the session of the lock gives itself.
func SessionSettings() []Setting { return slices.Clone(sessionSettings) }

// HoldWriterReporting is HoldWriter with report between two reports of the holder.
func HoldWriterReporting(ctx context.Context, url string, waiting func(Holder),
	report time.Duration) (*Writer, error) {
	return holdWriter(ctx, url, waiting, report)
}
