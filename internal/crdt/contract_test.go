//go:build contract

package crdt

import (
	"bytes"
	"os"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

func loadUpstreamDescriptors(t *testing.T) protoreflect.FileDescriptor {
	t.Helper()
	path := os.Getenv("SYNC_PROTO_DESCRIPTOR")
	if path == "" {
		t.Fatal("SYNC_PROTO_DESCRIPTOR env var must point to a compiled FileDescriptorSet from Actual's sync.proto")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read descriptor set %s: %v", path, err)
	}
	var fds descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(raw, &fds); err != nil {
		t.Fatalf("unmarshal FileDescriptorSet: %v", err)
	}
	files, err := protodesc.NewFiles(&fds)
	if err != nil {
		t.Fatalf("protodesc.NewFiles: %v", err)
	}
	var syncFile protoreflect.FileDescriptor
	files.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		if fd.Messages().ByName("SyncRequest") != nil {
			syncFile = fd
			return false
		}
		return true
	})
	if syncFile == nil {
		t.Fatal("SyncRequest message not found in FileDescriptorSet")
	}
	return syncFile
}

func TestUpstreamProtoSchemaContract(t *testing.T) {
	fd := loadUpstreamDescriptors(t)

	type fieldSpec struct {
		name     protoreflect.Name
		number   protoreflect.FieldNumber
		kind     protoreflect.Kind
		repeated bool
	}

	expected := map[protoreflect.Name][]fieldSpec{
		"EncryptedData": {
			{name: "iv", number: 1, kind: protoreflect.BytesKind},
			{name: "authTag", number: 2, kind: protoreflect.BytesKind},
			{name: "data", number: 3, kind: protoreflect.BytesKind},
		},
		"Message": {
			{name: "dataset", number: 1, kind: protoreflect.StringKind},
			{name: "row", number: 2, kind: protoreflect.StringKind},
			{name: "column", number: 3, kind: protoreflect.StringKind},
			{name: "value", number: 4, kind: protoreflect.StringKind},
		},
		"MessageEnvelope": {
			{name: "timestamp", number: 1, kind: protoreflect.StringKind},
			{name: "isEncrypted", number: 2, kind: protoreflect.BoolKind},
			{name: "content", number: 3, kind: protoreflect.BytesKind},
		},
		"SyncRequest": {
			{name: "messages", number: 1, kind: protoreflect.MessageKind, repeated: true},
			{name: "fileId", number: 2, kind: protoreflect.StringKind},
			{name: "groupId", number: 3, kind: protoreflect.StringKind},
			{name: "keyId", number: 5, kind: protoreflect.StringKind},
			{name: "since", number: 6, kind: protoreflect.StringKind},
		},
		"SyncResponse": {
			{name: "messages", number: 1, kind: protoreflect.MessageKind, repeated: true},
			{name: "merkle", number: 2, kind: protoreflect.StringKind},
		},
	}

	for msgName, specs := range expected {
		md := fd.Messages().ByName(msgName)
		if md == nil {
			t.Fatalf("upstream sync.proto missing message %q", msgName)
		}
		if md.Fields().Len() != len(specs) {
			t.Errorf("upstream %s has %d fields, expected %d (upstream schema may have changed)", msgName, md.Fields().Len(), len(specs))
		}
		for _, sp := range specs {
			fld := md.Fields().ByName(sp.name)
			if fld == nil {
				t.Errorf("upstream %s missing field %q", msgName, sp.name)
				continue
			}
			if fld.Number() != sp.number {
				t.Errorf("upstream %s.%s field number = %d, want %d", msgName, sp.name, fld.Number(), sp.number)
			}
			if fld.Kind() != sp.kind {
				t.Errorf("upstream %s.%s kind = %v, want %v", msgName, sp.name, fld.Kind(), sp.kind)
			}
			if (fld.Cardinality() == protoreflect.Repeated) != sp.repeated {
				t.Errorf("upstream %s.%s repeated = %v, want %v", msgName, sp.name, fld.Cardinality() == protoreflect.Repeated, sp.repeated)
			}
		}
	}
}

func TestUpstreamProtoWireBidirectional(t *testing.T) {
	fd := loadUpstreamDescriptors(t)

	edDesc := fd.Messages().ByName("EncryptedData")
	msgDesc := fd.Messages().ByName("Message")
	envDesc := fd.Messages().ByName("MessageEnvelope")
	reqDesc := fd.Messages().ByName("SyncRequest")
	respDesc := fd.Messages().ByName("SyncResponse")

	// 1. Go crdt -> dynamicpb (upstream schema)
	goED := &EncryptedData{IV: []byte("123456789012"), AuthTag: []byte("1234567890123456"), Data: []byte("ciphertext")}
	dynED := dynamicpb.NewMessage(edDesc)
	if err := proto.Unmarshal(goED.Marshal(), dynED); err != nil {
		t.Fatalf("dynamicpb unmarshal EncryptedData: %v", err)
	}
	if !bytes.Equal(dynED.Get(edDesc.Fields().ByName("iv")).Bytes(), goED.IV) ||
		!bytes.Equal(dynED.Get(edDesc.Fields().ByName("authTag")).Bytes(), goED.AuthTag) ||
		!bytes.Equal(dynED.Get(edDesc.Fields().ByName("data")).Bytes(), goED.Data) {
		t.Fatal("EncryptedData mismatch between Go crdt and upstream sync.proto")
	}

	goMsg := &Message{Dataset: "transactions", Row: "tx-1", Column: "amount", Value: "N:-550"}
	dynMsg := dynamicpb.NewMessage(msgDesc)
	if err := proto.Unmarshal(goMsg.Marshal(), dynMsg); err != nil {
		t.Fatalf("dynamicpb unmarshal Message: %v", err)
	}
	if dynMsg.Get(msgDesc.Fields().ByName("dataset")).String() != goMsg.Dataset ||
		dynMsg.Get(msgDesc.Fields().ByName("row")).String() != goMsg.Row ||
		dynMsg.Get(msgDesc.Fields().ByName("column")).String() != goMsg.Column ||
		dynMsg.Get(msgDesc.Fields().ByName("value")).String() != goMsg.Value {
		t.Fatal("Message mismatch between Go crdt and upstream sync.proto")
	}

	goReq := &SyncRequest{
		FileID:  "file-1",
		GroupID: "group-1",
		KeyID:   "key-1",
		Since:   "2026-12-18T00:00:00.000Z-0000-0123456789ABCDEF",
		Messages: []MessageEnvelope{
			{
				Timestamp:   "2026-12-18T00:00:01.000Z-0001-0123456789ABCDEF",
				IsEncrypted: true,
				Content:     goED.Marshal(),
			},
		},
	}
	dynReq := dynamicpb.NewMessage(reqDesc)
	if err := proto.Unmarshal(goReq.Marshal(), dynReq); err != nil {
		t.Fatalf("dynamicpb unmarshal SyncRequest: %v", err)
	}
	if dynReq.Get(reqDesc.Fields().ByName("fileId")).String() != goReq.FileID ||
		dynReq.Get(reqDesc.Fields().ByName("groupId")).String() != goReq.GroupID ||
		dynReq.Get(reqDesc.Fields().ByName("keyId")).String() != goReq.KeyID ||
		dynReq.Get(reqDesc.Fields().ByName("since")).String() != goReq.Since {
		t.Fatal("SyncRequest header fields mismatch between Go crdt and upstream sync.proto")
	}
	list := dynReq.Get(reqDesc.Fields().ByName("messages")).List()
	if list.Len() != 1 {
		t.Fatalf("SyncRequest.messages len = %d, want 1", list.Len())
	}
	gotEnv := list.Get(0).Message()
	if gotEnv.Get(envDesc.Fields().ByName("timestamp")).String() != goReq.Messages[0].Timestamp ||
		!gotEnv.Get(envDesc.Fields().ByName("isEncrypted")).Bool() ||
		!bytes.Equal(gotEnv.Get(envDesc.Fields().ByName("content")).Bytes(), goReq.Messages[0].Content) {
		t.Fatal("SyncRequest.messages[0] mismatch between Go crdt and upstream sync.proto")
	}

	// 2. dynamicpb (upstream schema) -> Go crdt
	dynResp := dynamicpb.NewMessage(respDesc)
	dynResp.Set(respDesc.Fields().ByName("merkle"), protoreflect.ValueOfString(`{"hash":42}`))
	dynEnv := dynamicpb.NewMessage(envDesc)
	dynEnv.Set(envDesc.Fields().ByName("timestamp"), protoreflect.ValueOfString("2026-12-18T00:00:02.000Z-0000-ABCDEF0123456789"))
	dynEnv.Set(envDesc.Fields().ByName("isEncrypted"), protoreflect.ValueOfBool(false))
	dynEnv.Set(envDesc.Fields().ByName("content"), protoreflect.ValueOfBytes(goMsg.Marshal()))
	dynResp.Mutable(respDesc.Fields().ByName("messages")).List().Append(protoreflect.ValueOfMessage(dynEnv))

	wireResp, err := proto.Marshal(dynResp)
	if err != nil {
		t.Fatalf("dynamicpb marshal SyncResponse: %v", err)
	}
	goResp, err := UnmarshalSyncResponse(wireResp)
	if err != nil {
		t.Fatalf("crdt.UnmarshalSyncResponse: %v", err)
	}
	if goResp.Merkle != `{"hash":42}` || len(goResp.Messages) != 1 {
		t.Fatalf("unexpected SyncResponse decoded from upstream wire bytes: %+v", goResp)
	}
	decodedMsg, err := goResp.Messages[0].Decode(nil)
	if err != nil {
		t.Fatalf("decode inner message: %v", err)
	}
	if *decodedMsg != *goMsg {
		t.Fatalf("inner Message mismatch: got %+v, want %+v", decodedMsg, goMsg)
	}
}
