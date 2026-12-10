package routing

import (
	"encoding/json"
	"sync"
	"testing"
)

// The baseline server refuses a request whose ID is still in flight for the
// same session, so every hop needs an ID of its own, however many calls run at
// once and wherever they come from.
func TestEveryHopHasItsOwnID(t *testing.T) {
	const workers, perWorker = 16, 50
	ids := make(chan string, workers*perWorker)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perWorker {
				raw, err := hopRequest("query", map[string]any{"sql": "SELECT 1"})
				if err != nil {
					t.Error(err)
					return
				}
				var message struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				if err := json.Unmarshal(raw, &message); err != nil {
					t.Error(err)
					return
				}
				id, ok := message.ID.(string)
				if !ok || id == "" || message.Method != "tools/call" {
					t.Errorf("hop request = %s, want a tools/call with a string ID", raw)
					return
				}
				ids <- id
			}
		}()
	}
	wg.Wait()
	close(ids)

	seen := map[string]bool{}
	for id := range ids {
		if seen[id] {
			t.Fatalf("hop ID %q was used twice", id)
		}
		seen[id] = true
	}
	if len(seen) != workers*perWorker {
		t.Fatalf("got %d distinct IDs, want %d", len(seen), workers*perWorker)
	}
}
