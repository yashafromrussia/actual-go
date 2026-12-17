package crdt

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/yashafromrussia/actual-go/internal/crypto"
)

// EncryptedData mirrors Actual's sync.proto EncryptedData message.
type EncryptedData struct {
	IV      []byte
	AuthTag []byte
	Data    []byte
}

// Marshal encodes EncryptedData into protobuf wire format.
func (e *EncryptedData) Marshal() []byte {
	var b []byte
	if len(e.IV) > 0 {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, e.IV)
	}
	if len(e.AuthTag) > 0 {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, e.AuthTag)
	}
	if len(e.Data) > 0 {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendBytes(b, e.Data)
	}
	return b
}

// UnmarshalEncryptedData decodes EncryptedData from protobuf wire format.
func UnmarshalEncryptedData(b []byte) (*EncryptedData, error) {
	out := &EncryptedData{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, fmt.Errorf("EncryptedData tag: %w", protowire.ParseError(n))
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, fmt.Errorf("EncryptedData.iv: %w", protowire.ParseError(m))
			}
			out.IV = append([]byte(nil), v...)
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, fmt.Errorf("EncryptedData.authTag: %w", protowire.ParseError(m))
			}
			out.AuthTag = append([]byte(nil), v...)
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, fmt.Errorf("EncryptedData.data: %w", protowire.ParseError(m))
			}
			out.Data = append([]byte(nil), v...)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, fmt.Errorf("EncryptedData unknown field %d: %w", num, protowire.ParseError(m))
			}
			b = b[m:]
		}
	}
	return out, nil
}

// Message mirrors Actual's sync.proto Message (a single column mutation).
type Message struct {
	Dataset string
	Row     string
	Column  string
	Value   string
}

// EncodeValue encodes a Go value into Actual's typed CRDT string format:
//   - string -> "S:<value>"
//   - int/int64/float64/bool -> "N:<value>"
//   - nil -> "0:None"
func EncodeValue(v any) (string, error) {
	if v == nil {
		return "0:None", nil
	}
	switch val := v.(type) {
	case string:
		return "S:" + val, nil
	case *string:
		if val == nil {
			return "0:None", nil
		}
		return "S:" + *val, nil
	case int:
		return "N:" + strconv.Itoa(val), nil
	case int64:
		return "N:" + strconv.FormatInt(val, 10), nil
	case *int64:
		if val == nil {
			return "0:None", nil
		}
		return "N:" + strconv.FormatInt(*val, 10), nil
	case float64:
		if val == math.Trunc(val) && !math.IsInf(val, 0) && !math.IsNaN(val) {
			return "N:" + strconv.FormatInt(int64(val), 10), nil
		}
		return "N:" + strconv.FormatFloat(val, 'f', -1, 64), nil
	case bool:
		if val {
			return "N:1", nil
		}
		return "N:0", nil
	default:
		return "", fmt.Errorf("unsupported CRDT value type %T", v)
	}
}

// DecodeValue decodes Actual's typed CRDT string format into a Go value
// (string, int64, float64, or nil).
func (m *Message) DecodeValue() (any, error) {
	datatype, raw, ok := strings.Cut(m.Value, ":")
	if !ok {
		return nil, fmt.Errorf("invalid CRDT value %q: missing type prefix", m.Value)
	}
	switch datatype {
	case "S":
		return raw, nil
	case "N":
		if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid numeric CRDT value %q: %w", m.Value, err)
		}
		return f, nil
	case "0":
		return nil, nil
	default:
		return nil, fmt.Errorf("unsupported CRDT datatype %q", datatype)
	}
}

// Marshal encodes Message into protobuf wire format.
func (m *Message) Marshal() []byte {
	var b []byte
	if m.Dataset != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, m.Dataset)
	}
	if m.Row != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, m.Row)
	}
	if m.Column != "" {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, m.Column)
	}
	if m.Value != "" {
		b = protowire.AppendTag(b, 4, protowire.BytesType)
		b = protowire.AppendString(b, m.Value)
	}
	return b
}

// UnmarshalMessage decodes Message from protobuf wire format.
func UnmarshalMessage(b []byte) (*Message, error) {
	out := &Message{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, fmt.Errorf("Message tag: %w", protowire.ParseError(n))
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("parse Message.dataset: %w", protowire.ParseError(m))
			}
			out.Dataset = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("parse Message.row: %w", protowire.ParseError(m))
			}
			out.Row = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("parse Message.column: %w", protowire.ParseError(m))
			}
			out.Column = v
			b = b[m:]
		case 4:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("parse Message.value: %w", protowire.ParseError(m))
			}
			out.Value = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, fmt.Errorf("Message unknown field %d: %w", num, protowire.ParseError(m))
			}
			b = b[m:]
		}
	}
	return out, nil
}

// MessageEnvelope mirrors Actual's sync.proto MessageEnvelope.
type MessageEnvelope struct {
	Timestamp   string
	IsEncrypted bool
	Content     []byte
}

// WrapMessage serializes and optionally encrypts a Message into a MessageEnvelope.
func WrapMessage(msg *Message, timestamp string, masterKey []byte) (MessageEnvelope, error) {
	content := msg.Marshal()
	isEncrypted := false
	if len(masterKey) > 0 {
		iv, authTag, ciphertext, err := crypto.EncryptRaw(masterKey, content)
		if err != nil {
			return MessageEnvelope{}, err
		}
		ed := &EncryptedData{IV: iv, AuthTag: authTag, Data: ciphertext}
		content = ed.Marshal()
		isEncrypted = true
	}
	return MessageEnvelope{
		Timestamp:   timestamp,
		IsEncrypted: isEncrypted,
		Content:     content,
	}, nil
}

// Decode decrypts (if encrypted) and unmarshals the inner Message.
func (e *MessageEnvelope) Decode(masterKey []byte) (*Message, error) {
	content := e.Content
	if e.IsEncrypted {
		if len(masterKey) == 0 {
			return nil, fmt.Errorf("%w: master key required for encrypted sync message", crypto.ErrDecryptionFailed)
		}
		ed, err := UnmarshalEncryptedData(content)
		if err != nil {
			return nil, err
		}
		content, err = crypto.Decrypt(masterKey, ed.IV, ed.Data, ed.AuthTag)
		if err != nil {
			return nil, err
		}
	}
	return UnmarshalMessage(content)
}

// Marshal encodes MessageEnvelope into protobuf wire format.
func (e *MessageEnvelope) Marshal() []byte {
	var b []byte
	if e.Timestamp != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, e.Timestamp)
	}
	if e.IsEncrypted {
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if len(e.Content) > 0 {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendBytes(b, e.Content)
	}
	return b
}

// UnmarshalMessageEnvelope decodes MessageEnvelope from protobuf wire format.
func UnmarshalMessageEnvelope(b []byte) (MessageEnvelope, error) {
	var out MessageEnvelope
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return out, fmt.Errorf("MessageEnvelope tag: %w", protowire.ParseError(n))
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return out, fmt.Errorf("MessageEnvelope.timestamp: %w", protowire.ParseError(m))
			}
			out.Timestamp = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return out, fmt.Errorf("MessageEnvelope.isEncrypted: %w", protowire.ParseError(m))
			}
			out.IsEncrypted = v != 0
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return out, fmt.Errorf("MessageEnvelope.content: %w", protowire.ParseError(m))
			}
			out.Content = append([]byte(nil), v...)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return out, fmt.Errorf("MessageEnvelope unknown field %d: %w", num, protowire.ParseError(m))
			}
			b = b[m:]
		}
	}
	return out, nil
}

// SyncRequest mirrors Actual's sync.proto SyncRequest.
type SyncRequest struct {
	Messages []MessageEnvelope
	FileID   string
	GroupID  string
	KeyID    string
	Since    string
}

// Marshal encodes SyncRequest into protobuf wire format.
func (r *SyncRequest) Marshal() []byte {
	var b []byte
	for i := range r.Messages {
		raw := r.Messages[i].Marshal()
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, raw)
	}
	if r.FileID != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.FileID)
	}
	if r.GroupID != "" {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, r.GroupID)
	}
	if r.KeyID != "" {
		b = protowire.AppendTag(b, 5, protowire.BytesType)
		b = protowire.AppendString(b, r.KeyID)
	}
	if r.Since != "" {
		b = protowire.AppendTag(b, 6, protowire.BytesType)
		b = protowire.AppendString(b, r.Since)
	}
	return b
}

// UnmarshalSyncRequest decodes SyncRequest from protobuf wire format.
func UnmarshalSyncRequest(b []byte) (*SyncRequest, error) {
	out := &SyncRequest{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, fmt.Errorf("SyncRequest tag: %w", protowire.ParseError(n))
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, fmt.Errorf("SyncRequest.messages: %w", protowire.ParseError(m))
			}
			env, err := UnmarshalMessageEnvelope(v)
			if err != nil {
				return nil, err
			}
			out.Messages = append(out.Messages, env)
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("SyncRequest.fileId: %w", protowire.ParseError(m))
			}
			out.FileID = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("SyncRequest.groupId: %w", protowire.ParseError(m))
			}
			out.GroupID = v
			b = b[m:]
		case 5:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("SyncRequest.keyId: %w", protowire.ParseError(m))
			}
			out.KeyID = v
			b = b[m:]
		case 6:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("SyncRequest.since: %w", protowire.ParseError(m))
			}
			out.Since = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, fmt.Errorf("SyncRequest unknown field %d: %w", num, protowire.ParseError(m))
			}
			b = b[m:]
		}
	}
	return out, nil
}

// SyncResponse mirrors Actual's sync.proto SyncResponse.
type SyncResponse struct {
	Messages []MessageEnvelope
	Merkle   string
}

// Marshal encodes SyncResponse into protobuf wire format.
func (r *SyncResponse) Marshal() []byte {
	var b []byte
	for i := range r.Messages {
		raw := r.Messages[i].Marshal()
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, raw)
	}
	if r.Merkle != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, r.Merkle)
	}
	return b
}

// UnmarshalSyncResponse decodes SyncResponse from protobuf wire format.
func UnmarshalSyncResponse(b []byte) (*SyncResponse, error) {
	out := &SyncResponse{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, fmt.Errorf("SyncResponse tag: %w", protowire.ParseError(n))
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, fmt.Errorf("SyncResponse.messages: %w", protowire.ParseError(m))
			}
			env, err := UnmarshalMessageEnvelope(v)
			if err != nil {
				return nil, err
			}
			out.Messages = append(out.Messages, env)
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, fmt.Errorf("SyncResponse.merkle: %w", protowire.ParseError(m))
			}
			out.Merkle = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, fmt.Errorf("SyncResponse unknown field %d: %w", num, protowire.ParseError(m))
			}
			b = b[m:]
		}
	}
	return out, nil
}
