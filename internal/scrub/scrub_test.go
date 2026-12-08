package scrub_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// The cases of Text, ReplaceValues, JSON and Cut are in testdata/vectors.json, which the
// tests of the Python mirror of the scrubber read as well.

func TestAddAndTextRunConcurrently(t *testing.T) {
	t.Cleanup(scrub.Forget)
	var group sync.WaitGroup
	for i := range 16 {
		group.Add(2)
		go func() {
			defer group.Done()
			scrub.Add(fmt.Sprintf("known-value-%04d", i))
		}()
		go func() {
			defer group.Done()
			scrub.Text("the text has known-value-0003 and more")
		}()
	}
	group.Wait()
	if out := scrub.Text("known-value-0003 known-value-0015"); out != "[REDACTED] [REDACTED]" {
		t.Errorf("a value that was added concurrently stays: %q", out)
	}
}
