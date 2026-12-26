package requestdiag

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// Structure is the only part of the scanner exposed to Ops. No input spans,
// labels, argument values or raw IDs survive the bounded scan.
type Structure struct {
	Size                  string `json:"size"`
	InputItems            int    `json:"input_item_count"`
	Tools                 int    `json:"tool_count"`
	Calls                 int    `json:"tool_call_count"`
	Outputs               int    `json:"tool_output_count"`
	Unmatched             int    `json:"unmatched_tool_output_count"`
	Duplicates            int    `json:"duplicate_call_id_count"`
	Reasoning             int    `json:"reasoning_count"`
	Encrypted             int    `json:"encrypted_reasoning_count"`
	HasCompaction         bool   `json:"has_compaction"`
	HasPreviousResponseID bool   `json:"has_previous_response_id"`
	OutputSize            string `json:"tool_output_size"`
	EncryptedSize         string `json:"encrypted_size"`
	ShapeTag              string `json:"request_shape_hash"`
	SessionTag            string `json:"session_hash,omitempty"`
}

// Snapshot protects queue consumers from accidental free-form fields and
// from changes to the request-local trace after the snapshot is taken.
func (a Structure) Snapshot() *Structure {
	for _, size := range []string{a.Size, a.OutputSize, a.EncryptedSize} {
		switch size {
		case "0", "0-1KB", "1-16KB", "16-256KB", "256KB-1MB", "1-5MB", "5-10MB", "10-20MB", ">20MB":
		default:
			return nil
		}
	}
	for _, tag := range []string{a.ShapeTag, a.SessionTag} {
		if tag == "" {
			continue
		}
		if len(tag) != 24 {
			return nil
		}
		if _, err := hex.DecodeString(tag); err != nil {
			return nil
		}
	}
	for _, count := range []int{a.InputItems, a.Tools, a.Calls, a.Outputs, a.Unmatched, a.Duplicates, a.Reasoning, a.Encrypted} {
		if count < 0 || count > 16384 {
			return nil
		}
	}
	return &a
}

type pairCounts struct{ calls, outputs int }

func (s *scanner) nonemptyString() bool {
	return s.peek() == '"' && s.pos+1 < len(s.b) && s.b[s.pos+1] != '"'
}

func (s *scanner) observeItem(typ string, callID, itemID []byte, named bool, encrypted, output int) {
	a := s.summary
	var category byte
	switch typ {
	case "function_call", "custom_tool_call", "tool_call", "local_shell_call", "tool_search_call", "mcp_tool_call":
		a.Calls++
		category = 'c'
	case "function_call_output", "custom_tool_call_output", "tool_search_output", "mcp_tool_call_output":
		a.Outputs++
		s.outputBytes += output
		category = 'o'
	case "item_reference":
		category = 'i'
		callID = itemID
	case "reasoning":
		category = 'r'
		a.Reasoning++
		if encrypted > 0 {
			a.Encrypted++
			s.encryptedBytes += encrypted
			category = 'e'
		}
	case "compaction", "compaction_trigger", "compaction_summary", "context_compaction":
		category = 'p'
		a.HasCompaction = true
	case "message", "":
		category = 'm'
	default:
		category = '?'
	}
	s.order = append(s.order, category)
	if category != 'c' && category != 'i' && category != 'o' {
		return
	}
	if len(callID) == 0 {
		if category == 'o' && !(typ == "function_call_output" && named) {
			a.Unmatched++
		}
		return
	}
	if s.pairs == nil {
		s.pairs = make(map[string]pairCounts)
	}
	p := s.pairs[string(callID)]
	if category == 'o' {
		p.outputs++
	} else {
		p.calls++
	}
	s.pairs[string(callID)] = p
	if len(s.pairs) > 2048 {
		s.fail("pair_limit")
	}
}

func (s *scanner) finishStructure() {
	a := s.summary
	for _, p := range s.pairs {
		if p.calls == 0 {
			a.Unmatched += p.outputs
		}
		a.Duplicates += max(0, p.calls-1) + max(0, p.outputs-1)
	}
	a.OutputSize = sizeBucket(s.outputBytes)
	a.EncryptedSize = sizeBucket(s.encryptedBytes)
	a.ShapeTag = privateTag("shape-v1", string(s.order), countBucket(a.InputItems), countBucket(a.Tools), countBucket(a.Unmatched), fmt.Sprint(a.HasPreviousResponseID))
}

// Correlation is local to one process and UTC day. Session tags also require
// an authenticated subject and tenant. They are never used as routing keys.
var tagKey struct {
	sync.Mutex
	day int64
	key [32]byte
}

func privateTag(parts ...string) string {
	day := time.Now().Unix() / 86400
	tagKey.Lock()
	if day != tagKey.day {
		rand.Read(tagKey.key[:])
		tagKey.day = day
	}
	key := tagKey.key
	tagKey.Unlock()
	mac := hmac.New(sha256.New, key[:])
	for _, part := range parts {
		fmt.Fprintf(mac, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(mac.Sum(nil)[:12])
}

func (d *Trace) TagSession(group, user int64, session string) {
	if d == nil || !d.sampleShape || group <= 0 || user <= 0 || session == "" || len(session) > 512 {
		return
	}
	d.session = privateTag("session-v1", fmt.Sprint(group), fmt.Sprint(user), session)
	if d.report.Structure != nil {
		d.report.Structure.SessionTag = d.session
	}
}
