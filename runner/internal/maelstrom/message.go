// Package maelstrom holds the shared JSON-over-stdio wire envelope.
package maelstrom

import (
	"bytes"
	"encoding/json"
)

// Message is routed between nodes or returned to the requesting client.
type Message struct {
	Src  string         `json:"src"`
	Dest string         `json:"dest"`
	Body map[string]any `json:"body"`
}

func (m *Message) UnmarshalJSON(data []byte) error {
	// Nodes may send arbitrary nested JSON. Decoding the body through
	// float64 would silently change integers above 2^53 on the next hop.
	type envelope Message
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode((*envelope)(m))
}
