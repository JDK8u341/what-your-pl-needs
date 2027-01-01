package maelstrom

import (
	"encoding/json"
	"testing"
)

func TestRelayPreservesNumbers(t *testing.T) {
	const raw = `{"src":"n0","dest":"n1","body":{"in_reply_to":9007199254740993,"message":[{"number":9223372036854775807}]}}`
	var msg Message
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(msg)
	if err != nil || string(out) != raw {
		t.Fatalf("relay changed integer payload/ID: got %s (%v)", out, err)
	}
}
