package crdt

import (
	"testing"

	"github.com/yashafromrussia/actual-go/internal/crypto"
)

func TestSyncRequestAndResponseRoundTripEncrypted(t *testing.T) {
	key, err := crypto.DeriveKey("test-password", "test-salt")
	if err != nil {
		t.Fatalf("DeriveKey: %v", err)
	}

	valStr, err := EncodeValue("Coffee Shop")
	if err != nil {
		t.Fatalf("EncodeValue string: %v", err)
	}
	valNum, err := EncodeValue(int64(-550))
	if err != nil {
		t.Fatalf("EncodeValue int64: %v", err)
	}
	valNil, err := EncodeValue(nil)
	if err != nil {
		t.Fatalf("EncodeValue nil: %v", err)
	}

	msgs := []*Message{
		{Dataset: "transactions", Row: "row-1", Column: "notes", Value: valStr},
		{Dataset: "transactions", Row: "row-1", Column: "amount", Value: valNum},
		{Dataset: "transactions", Row: "row-1", Column: "category", Value: valNil},
	}

	clock := NewHULC("AABBCCDDEEFF0011")
	req := &SyncRequest{
		FileID:  "file-1",
		GroupID: "group-1",
		KeyID:   "key-1",
		Since:   NullTimestamp(clock.ClientID()),
	}
	for _, m := range msgs {
		ts, err := clock.Next()
		if err != nil {
			t.Fatalf("clock.Next: %v", err)
		}
		env, err := WrapMessage(m, ts, key)
		if err != nil {
			t.Fatalf("WrapMessage: %v", err)
		}
		req.Messages = append(req.Messages, env)
	}

	wire := req.Marshal()
	decodedReq, err := UnmarshalSyncRequest(wire)
	if err != nil {
		t.Fatalf("UnmarshalSyncRequest: %v", err)
	}
	if decodedReq.FileID != "file-1" || decodedReq.GroupID != "group-1" || decodedReq.KeyID != "key-1" {
		t.Fatalf("unexpected request metadata: %+v", decodedReq)
	}
	if len(decodedReq.Messages) != len(msgs) {
		t.Fatalf("expected %d messages, got %d", len(msgs), len(decodedReq.Messages))
	}

	for i, env := range decodedReq.Messages {
		if !env.IsEncrypted {
			t.Fatalf("expected message %d to be encrypted", i)
		}
		got, err := env.Decode(key)
		if err != nil {
			t.Fatalf("Decode message %d: %v", i, err)
		}
		if *got != *msgs[i] {
			t.Fatalf("message %d mismatch: got %+v, want %+v", i, got, msgs[i])
		}
	}

	// Verify SyncResponse round-trip
	resp := &SyncResponse{
		Messages: decodedReq.Messages,
		Merkle:   `{"hash":12345}`,
	}
	respWire := resp.Marshal()
	gotResp, err := UnmarshalSyncResponse(respWire)
	if err != nil {
		t.Fatalf("UnmarshalSyncResponse: %v", err)
	}
	if gotResp.Merkle != resp.Merkle || len(gotResp.Messages) != len(msgs) {
		t.Fatalf("unexpected SyncResponse: %+v", gotResp)
	}
}
