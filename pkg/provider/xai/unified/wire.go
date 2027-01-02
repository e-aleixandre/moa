// Package unified implements the native Go Connect-RPC + Protobuf HTTP/2
// transport for Grok 5 Beta via the Grok Build unified backend
// (https://api2.cursor.sh).
package unified

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
)

// Protobuf wire types.
const (
	WireVarint  = 0
	WireFixed64 = 1
	WireBytes   = 2
	WireFixed32 = 5
)

// Connect-RPC streaming envelope flags.
const (
	FlagNone       byte = 0x00
	FlagCompressed byte = 0x01
	FlagEndStream  byte = 0x02
)

const maxEnvelopeSize = 64 << 20 // 64 MiB safety cap

// AppendVarint appends a base-128 varint to b.
func AppendVarint(b []byte, v uint64) []byte {
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(buf[:], v)
	return append(b, buf[:n]...)
}

// AppendTag appends a protobuf field tag (fieldNum << 3 | wireType).
func AppendTag(b []byte, fieldNum uint32, wireType uint32) []byte {
	return AppendVarint(b, uint64(fieldNum)<<3|uint64(wireType))
}

// AppendString appends a string field if s is non-empty (proto3 default).
func AppendString(b []byte, fieldNum uint32, s string) []byte {
	if s == "" {
		return b
	}
	return AppendStringAlways(b, fieldNum, s)
}

// AppendStringAlways appends a string field even when empty (for optional/map fields).
func AppendStringAlways(b []byte, fieldNum uint32, s string) []byte {
	b = AppendTag(b, fieldNum, WireBytes)
	b = AppendVarint(b, uint64(len(s)))
	return append(b, s...)
}

// AppendBytes appends a bytes field if data is non-empty.
func AppendBytes(b []byte, fieldNum uint32, data []byte) []byte {
	if len(data) == 0 {
		return b
	}
	b = AppendTag(b, fieldNum, WireBytes)
	b = AppendVarint(b, uint64(len(data)))
	return append(b, data...)
}

// AppendMessage appends an embedded message field if msg is non-empty.
func AppendMessage(b []byte, fieldNum uint32, msg []byte) []byte {
	return AppendBytes(b, fieldNum, msg)
}

// AppendMessageAlways appends an embedded message field even when empty
// (required for oneof presence and empty google.protobuf.Struct / Value).
func AppendMessageAlways(b []byte, fieldNum uint32, msg []byte) []byte {
	b = AppendTag(b, fieldNum, WireBytes)
	b = AppendVarint(b, uint64(len(msg)))
	return append(b, msg...)
}

// AppendBool appends a bool field if v is true.
func AppendBool(b []byte, fieldNum uint32, v bool) []byte {
	if !v {
		return b
	}
	return AppendBoolAlways(b, fieldNum, true)
}

// AppendBoolAlways appends a bool field unconditionally (for optional bools).
func AppendBoolAlways(b []byte, fieldNum uint32, v bool) []byte {
	b = AppendTag(b, fieldNum, WireVarint)
	if v {
		return append(b, 1)
	}
	return append(b, 0)
}

// AppendInt32 appends an int32/enum field if v != 0.
func AppendInt32(b []byte, fieldNum uint32, v int32) []byte {
	if v == 0 {
		return b
	}
	b = AppendTag(b, fieldNum, WireVarint)
	return AppendVarint(b, uint64(v))
}

// AppendUint64 appends a uint64 field if v != 0.
func AppendUint64(b []byte, fieldNum uint32, v uint64) []byte {
	if v == 0 {
		return b
	}
	b = AppendTag(b, fieldNum, WireVarint)
	return AppendVarint(b, v)
}

// AppendFloat32 appends a 32-bit float field.
func AppendFloat32(b []byte, fieldNum uint32, v float32) []byte {
	b = AppendTag(b, fieldNum, WireFixed32)
	return binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
}

// AppendFloat64 appends a 64-bit double field.
func AppendFloat64(b []byte, fieldNum uint32, v float64) []byte {
	b = AppendTag(b, fieldNum, WireFixed64)
	return binary.LittleEndian.AppendUint64(b, math.Float64bits(v))
}

// ConsumeVarint reads a base-128 varint from b.
func ConsumeVarint(b []byte) (uint64, int, error) {
	v, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, fmt.Errorf("invalid varint")
	}
	return v, n, nil
}

// ConsumeTag reads a protobuf tag from b, returning field number and wire type.
func ConsumeTag(b []byte) (uint32, uint32, int, error) {
	v, n, err := ConsumeVarint(b)
	if err != nil {
		return 0, 0, 0, err
	}
	fieldNum := uint32(v >> 3)
	wireType := uint32(v & 7)
	if fieldNum == 0 {
		return 0, 0, 0, fmt.Errorf("invalid field number 0")
	}
	return fieldNum, wireType, n, nil
}

// ConsumeBytes reads a length-delimited byte slice from b.
func ConsumeBytes(b []byte) ([]byte, int, error) {
	length, n, err := ConsumeVarint(b)
	if err != nil {
		return nil, 0, err
	}
	if length > uint64(len(b)-n) {
		return nil, 0, fmt.Errorf("truncated length-delimited field")
	}
	end := n + int(length)
	return b[n:end], end, nil
}

// ConsumeFixed64 reads a 64-bit little-endian value from b.
func ConsumeFixed64(b []byte) (uint64, int, error) {
	if len(b) < 8 {
		return 0, 0, fmt.Errorf("truncated fixed64")
	}
	return binary.LittleEndian.Uint64(b[:8]), 8, nil
}

// ConsumeFixed32 reads a 32-bit little-endian value from b.
func ConsumeFixed32(b []byte) (uint32, int, error) {
	if len(b) < 4 {
		return 0, 0, fmt.Errorf("truncated fixed32")
	}
	return binary.LittleEndian.Uint32(b[:4]), 4, nil
}

// SkipField skips an unknown field value according to its wire type.
func SkipField(b []byte, wireType uint32) (int, error) {
	switch wireType {
	case WireVarint:
		_, n, err := ConsumeVarint(b)
		return n, err
	case WireFixed64:
		_, n, err := ConsumeFixed64(b)
		return n, err
	case WireBytes:
		_, n, err := ConsumeBytes(b)
		return n, err
	case WireFixed32:
		_, n, err := ConsumeFixed32(b)
		return n, err
	default:
		return 0, fmt.Errorf("unsupported wire type %d", wireType)
	}
}

// EncodeStruct encodes a JSON-compatible map into google.protobuf.Struct:
//
//	message Struct { map<string, Value> fields = 1; }
func EncodeStruct(m map[string]any) []byte {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []byte
	for _, k := range keys {
		var entry []byte
		entry = AppendStringAlways(entry, 1, k)
		entry = AppendMessageAlways(entry, 2, EncodeValue(m[k]))
		out = AppendMessageAlways(out, 1, entry)
	}
	return out
}

// EncodeValue encodes a JSON-compatible value into google.protobuf.Value:
//
//	1: null_value (NullValue=0)
//	2: number_value (double)
//	3: string_value (string)
//	4: bool_value (bool)
//	5: struct_value (Struct)
//	6: list_value (ListValue { repeated Value values = 1; })
func EncodeValue(v any) []byte {
	switch x := v.(type) {
	case nil:
		var out []byte
		out = AppendTag(out, 1, WireVarint)
		return append(out, 0)
	case bool:
		return AppendBoolAlways(nil, 4, x)
	case string:
		return AppendStringAlways(nil, 3, x)
	case float64:
		return AppendFloat64(nil, 2, x)
	case float32:
		return AppendFloat64(nil, 2, float64(x))
	case int:
		return AppendFloat64(nil, 2, float64(x))
	case int64:
		return AppendFloat64(nil, 2, float64(x))
	case int32:
		return AppendFloat64(nil, 2, float64(x))
	case uint64:
		return AppendFloat64(nil, 2, float64(x))
	case json.Number:
		f, _ := x.Float64()
		return AppendFloat64(nil, 2, f)
	case map[string]any:
		return AppendMessageAlways(nil, 5, EncodeStruct(x))
	case []any:
		var list []byte
		for _, elem := range x {
			list = AppendMessageAlways(list, 1, EncodeValue(elem))
		}
		return AppendMessageAlways(nil, 6, list)
	default:
		// Fallback via JSON round-trip for typed maps/slices.
		raw, err := json.Marshal(x)
		if err != nil {
			return AppendStringAlways(nil, 3, fmt.Sprint(x))
		}
		var generic any
		if err := json.Unmarshal(raw, &generic); err != nil {
			return AppendStringAlways(nil, 3, string(raw))
		}
		return EncodeValue(generic)
	}
}

// WriteEnvelope writes a Connect-RPC streaming frame: [1B flags][4B big-endian len][payload].
func WriteEnvelope(w io.Writer, flags byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = flags
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadEnvelope reads one Connect-RPC streaming frame, transparently gunzipping
// compressed payloads (flags & FlagCompressed).
func ReadEnvelope(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	flags := hdr[0]
	length := binary.BigEndian.Uint32(hdr[1:5])
	if length > maxEnvelopeSize {
		return 0, nil, fmt.Errorf("connect frame too large (%d bytes)", length)
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	if flags&FlagCompressed != 0 && len(payload) > 0 {
		gr, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return 0, nil, fmt.Errorf("connect gzip header: %w", err)
		}
		defer gr.Close() //nolint:errcheck
		unzipped, err := io.ReadAll(io.LimitReader(gr, maxEnvelopeSize+1))
		if err != nil {
			return 0, nil, fmt.Errorf("connect gzip read: %w", err)
		}
		if len(unzipped) > maxEnvelopeSize {
			return 0, nil, fmt.Errorf("connect uncompressed frame too large")
		}
		payload = unzipped
	}
	return flags, payload, nil
}

// ConnectEndStreamError represents an error carried in a Connect EndStreamResponse trailer.
type ConnectEndStreamError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *ConnectEndStreamError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("connect %s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("connect %s", e.Code)
}

// ParseEndStreamError inspects a Connect end-of-stream JSON trailer (FlagEndStream)
// and returns a *ConnectEndStreamError when an error object is present.
func ParseEndStreamError(payload []byte) *ConnectEndStreamError {
	if len(payload) == 0 {
		return nil
	}
	var env struct {
		Error *ConnectEndStreamError `json:"error"`
	}
	if err := json.Unmarshal(payload, &env); err != nil || env.Error == nil {
		return nil
	}
	if env.Error.Code == "" && env.Error.Message == "" {
		return nil
	}
	return env.Error
}
